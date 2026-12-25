// tests that change capture finds hand edits to GitOps-owned objects and only those, tracks no more objects than its cap, and leaves other objects' cache as it was

package agent

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakediscovery "k8s.io/client-go/discovery/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"
)

// argoTracking is the tracking id Argo CD writes on shop/web, a Deployment of its payments app
const argoTracking = "payments:apps/Deployment:shop/web"

// mfEntry takes a manager, operation, subresource, second and fields and gives back a managedFields entry as the API server writes it
func mfEntry(manager string, op metav1.ManagedFieldsOperationType, sub string, sec int, fields string) metav1.ManagedFieldsEntry {
	t := metav1.NewTime(time.Date(2026, 12, 21, 9, 0, sec, 0, time.UTC))
	return metav1.ManagedFieldsEntry{Manager: manager, Operation: op, Subresource: sub, Time: &t, APIVersion: "apps/v1",
		FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(fields)}
}

// deployment takes a UID, annotations and managedFields and gives back shop/web's metadata as the metadata client serves it
func deployment(uid string, ann map[string]string, mf ...metav1.ManagedFieldsEntry) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web", UID: types.UID(uid), Annotations: ann, ManagedFields: mf, ResourceVersion: "1", Generation: 1}}
}

// through takes the Watcher's transform for Deployments and an object and gives back the object as the cache keeps it
func through(t *testing.T, w *Watcher, m *metav1.PartialObjectMetadata) *metav1.PartialObjectMetadata {
	t.Helper()
	out, err := w.transform("apps", "Deployment")(m.DeepCopy())
	if err != nil {
		t.Fatal(err)
	}
	return out.(*metav1.PartialObjectMetadata)
}

// check that only a write by a manager other than the GitOps tool or the cluster, outside status, is a hand edit
func TestHandEdit(t *testing.T) {
	argo := map[string]string{"argocd.argoproj.io/tracking-id": argoTracking}
	flux := map[string]string{}
	synced := mfEntry("argocd-controller", metav1.ManagedFieldsOperationApply, "", 0, `{"f:spec":{"f:replicas":{}}}`)
	// going over each update and whether its a hand edit
	for _, tc := range []struct {
		name     string
		ann      map[string]string
		labels   map[string]string
		before   []metav1.ManagedFieldsEntry
		after    []metav1.ManagedFieldsEntry
		handEdit bool
	}{
		{name: "kubectl edit on an Argo CD object", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after:    []metav1.ManagedFieldsEntry{synced, mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:spec":{"f:replicas":{}}}`)},
			handEdit: true},
		{name: "a second kubectl edit by the same manager", ann: argo,
			before:   []metav1.ManagedFieldsEntry{synced, mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:spec":{"f:replicas":{}}}`)},
			after:    []metav1.ManagedFieldsEntry{synced, mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 9, `{"f:spec":{"f:replicas":{}}}`)},
			handEdit: true},
		{name: "kubectl scale on the scale subresource", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after:    []metav1.ManagedFieldsEntry{synced, mfEntry("kubectl", metav1.ManagedFieldsOperationUpdate, "scale", 5, `{"f:spec":{"f:replicas":{}}}`)},
			handEdit: true},
		{name: "Argo CD syncing", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{mfEntry("argocd-controller", metav1.ManagedFieldsOperationApply, "", 7, `{"f:spec":{"f:replicas":{},"f:template":{}}}`)}},
		{name: "Argo CD client-side apply", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{synced, mfEntry("argocd-application-controller", metav1.ManagedFieldsOperationUpdate, "", 7, `{"f:spec":{}}`)}},
		{name: "a foreign write to status", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{synced, mfEntry("acme-operator", metav1.ManagedFieldsOperationUpdate, "status", 5, `{"f:status":{}}`)}},
		{name: "kube-controller-manager", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{synced, mfEntry("kube-controller-manager", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:metadata":{}}`)}},
		{name: "a cloud's own managers", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{synced, mfEntry("eks", metav1.ManagedFieldsOperationApply, "", 5, `{"f:a":{}}`),
				mfEntry("eno", metav1.ManagedFieldsOperationApply, "", 5, `{"f:b":{}}`), mfEntry("glbc", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:c":{}}`),
				mfEntry("cloud-controller-manager", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:d":{}}`)}},
		{name: "AKS's Cilium operator and pod nanny", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{synced, mfEntry("cilium-operator-generic", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:a":{}}`),
				mfEntry("pod_nanny", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:b":{}}`)}},
		{name: "Karpenter writing its hashes", ann: argo, before: []metav1.ManagedFieldsEntry{synced},
			after: []metav1.ManagedFieldsEntry{synced, mfEntry("karpenter", metav1.ManagedFieldsOperationUpdate, "", 5,
				`{"f:metadata":{"f:annotations":{"f:karpenter.sh/nodepool-hash":{},"f:karpenter.sh/nodepool-hash-version":{}}}}`)}},
		{name: "Argo CD taking fields back in a revert", ann: argo,
			before: []metav1.ManagedFieldsEntry{synced, mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:spec":{"f:replicas":{},"f:paused":{}}}`)},
			after: []metav1.ManagedFieldsEntry{mfEntry("argocd-controller", metav1.ManagedFieldsOperationApply, "", 8, `{"f:spec":{"f:replicas":{},"f:paused":{}}}`),
				mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:spec":{"f:paused":{}}}`)}},
		{name: "kubectl patch on a Flux object", ann: flux, labels: map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"},
			before:   []metav1.ManagedFieldsEntry{mfEntry("kustomize-controller", metav1.ManagedFieldsOperationApply, "", 0, `{"f:spec":{}}`)},
			after:    []metav1.ManagedFieldsEntry{mfEntry("kustomize-controller", metav1.ManagedFieldsOperationApply, "", 0, `{"f:spec":{}}`), mfEntry("kubectl-patch", metav1.ManagedFieldsOperationUpdate, "", 3, `{"f:spec":{}}`)},
			handEdit: true},
		{name: "kustomize-controller on a Flux object", ann: flux, labels: map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps"},
			before: []metav1.ManagedFieldsEntry{mfEntry("kustomize-controller", metav1.ManagedFieldsOperationApply, "", 0, `{"f:spec":{}}`)},
			after:  []metav1.ManagedFieldsEntry{mfEntry("kustomize-controller", metav1.ManagedFieldsOperationApply, "", 4, `{"f:spec":{"f:x":{}}}`)}},
		{name: "kubectl edit on an object without a GitOps owner", before: []metav1.ManagedFieldsEntry{mfEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, "", 0, `{}`)},
			after: []metav1.ManagedFieldsEntry{mfEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, "", 0, `{}`), mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 5, `{}`)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Detector{MaxObjects: 10}
			w := &Watcher{Detector: d}
			before := deployment("u1", tc.ann, tc.before...)
			before.Labels = tc.labels
			after := deployment("u1", tc.ann, tc.after...)
			after.Labels = tc.labels
			// invoking through on each side and update with both, theyre defined above and in handedit.go
			d.update("apps", "Deployment", through(t, w, before), through(t, w, after))
			// checking if the hand edit count is as expected
			if got := d.Stats().HandEdits; (got == 1) != tc.handEdit || got > 1 {
				t.Fatalf("%d hand edits, want hand edit %v", got, tc.handEdit)
			}
		})
	}
}

// check that an object tracked only from this update on gives no hand edit, its first summary is the baseline
func TestHandEditBaseline(t *testing.T) {
	d := &Detector{MaxObjects: 10}
	w := &Watcher{Detector: d}
	ann := map[string]string{"argocd.argoproj.io/tracking-id": argoTracking}
	// the object before had no GitOps owner, so the cache kept no summary
	before := through(t, w, deployment("u1", nil, mfEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, "", 0, `{}`)))
	after := through(t, w, deployment("u1", ann, mfEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, "", 0, `{}`),
		mfEntry("argocd-controller", metav1.ManagedFieldsOperationApply, "", 5, `{}`)))
	d.update("apps", "Deployment", before, after)
	// checking if the adoption counted as a hand edit
	if n := d.Stats().HandEdits; n != 0 {
		t.Fatalf("%d hand edits when Argo CD adopted the object", n)
	}
}

// check that the cache keeps a compact summary for a GitOps-owned object, digest and no field paths, and an object without an owner exactly as stripCache leaves it
func TestHandEditCache(t *testing.T) {
	w := &Watcher{Detector: &Detector{MaxObjects: 10}}
	ann := map[string]string{lastApplied: `{"kind":"Deployment"}`, "team": "shop"}
	mf := []metav1.ManagedFieldsEntry{mfEntry("kubectl-client-side-apply", metav1.ManagedFieldsOperationUpdate, "", 0, `{"f:spec":{"f:replicas":{}}}`)}
	plain := deployment("u1", ann, mf...)
	// invoking stripCache for the cache as it is without change capture, its defined in watch.go
	want, _ := stripCache(plain.DeepCopy())
	// checking if the change capture transform leaves an object without a GitOps owner the same
	if got := through(t, w, plain); !reflect.DeepEqual(got, want) {
		t.Fatalf("an object without a GitOps owner changed in the cache\ngot  %+v\nwant %+v", got, want)
	}
	// checking if it isnt tracked
	if n := w.Detector.Stats().Tracked; n != 0 {
		t.Fatalf("%d objects tracked, want 0", n)
	}
	owned := deployment("u2", map[string]string{lastApplied: `{"kind":"Deployment"}`, "argocd.argoproj.io/tracking-id": argoTracking}, mf...)
	got := through(t, w, owned)
	// checking if the last-applied annotation is gone and the tracking id stays
	if _, ok := got.Annotations[lastApplied]; ok || got.Annotations["argocd.argoproj.io/tracking-id"] == "" {
		t.Fatalf("annotations %v", got.Annotations)
	}
	// checking if the summary keeps the manager, operation and time, and a digest in place of the fields
	e := got.ManagedFields[0]
	if len(got.ManagedFields) != 1 || e.Manager != "kubectl-client-side-apply" || e.Operation != metav1.ManagedFieldsOperationUpdate ||
		e.Time == nil || e.APIVersion != "" || e.FieldsType != "" || len(e.FieldsV1.GetRawBytes()) != digestLen {
		t.Fatalf("summary %+v", e)
	}
}

// check that no more objects are tracked than the cap, the rest are counted, and a deleted object frees its place
func TestHandEditCap(t *testing.T) {
	d := &Detector{MaxObjects: 2}
	w := &Watcher{Detector: d}
	ann := map[string]string{"argocd.argoproj.io/tracking-id": argoTracking}
	mf := mfEntry("argocd-controller", metav1.ManagedFieldsOperationApply, "", 0, `{}`)
	var kept []*metav1.PartialObjectMetadata
	// going over three owned objects with a cap of two
	for _, uid := range []string{"u1", "u2", "u3"} {
		kept = append(kept, through(t, w, deployment(uid, ann, mf)))
	}
	s := d.Stats()
	// checking if two are tracked, the third is counted and its cache holds no managed fields
	if s.Tracked != 2 || s.Untracked != 1 || kept[2].ManagedFields != nil {
		t.Fatalf("stats %+v, third object's managed fields %v", s, kept[2].ManagedFields)
	}
	// checking if a tracked object seen again stays tracked without counting past the cap
	through(t, w, deployment("u1", ann, mf))
	if s := d.Stats(); s.Tracked != 2 || s.Untracked != 1 {
		t.Fatalf("stats after an update %+v", s)
	}
	// a deleted object frees its place for the next
	d.deleted(kept[0])
	if got := through(t, w, deployment("u3", ann, mf)); got.ManagedFields == nil {
		t.Fatal("the third object was not tracked after a place freed")
	}
}

// check that the watch finds a hand edit from the metadata client's events, and still signals the change
func TestHandEditWatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ann := map[string]string{"argocd.argoproj.io/tracking-id": argoTracking}
	synced := mfEntry("argocd-controller", metav1.ManagedFieldsOperationApply, "", 0, `{"f:spec":{"f:replicas":{}}}`)
	web := deployment("u1", ann, synced)
	md := metadatafake.NewSimpleMetadataClient(scheme, web)
	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: []*metav1.APIResourceList{{
		GroupVersion: "apps/v1",
		APIResources: []metav1.APIResource{{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: []string{"get", "list", "watch"}}},
	}}}}
	d := &Detector{MaxObjects: 10}
	w := &Watcher{Discovery: disc, Metadata: md, Changes: make(chan struct{}, 1), Detector: d}
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.WaitSynced(ctx)
	// checking if the synced object is tracked
	if n := d.Stats().Tracked; n != 1 {
		t.Fatalf("%d objects tracked, want 1", n)
	}
	// a person scales it by hand
	edited := web.DeepCopy()
	edited.ResourceVersion, edited.Generation = "2", 2
	edited.ManagedFields = append(edited.ManagedFields, mfEntry("kubectl-edit", metav1.ManagedFieldsOperationUpdate, "", 5, `{"f:spec":{"f:replicas":{}}}`))
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	if _, err := md.Resource(gvr).Namespace("shop").(metadatafake.MetadataClient).UpdateFake(edited, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Changes:
	case <-time.After(5 * time.Second):
		t.Fatal("the edit did not count as a change")
	}
	// checking if the edit was found as a hand edit
	if n := d.Stats().HandEdits; n != 1 {
		t.Fatalf("%d hand edits, want 1", n)
	}
}

// check that /metrics serves change capture's counts when its on and leaves them out when its off
func TestHandEditMetrics(t *testing.T) {
	d := &Detector{MaxObjects: 1}
	d.handEdits.Add(3)
	d.untracked.Add(2)
	// serve takes an agent and gives back its /metrics text
	serve := func(a *Agent) string {
		rec := httptest.NewRecorder()
		MetricsHandler(a).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
		return rec.Body.String()
	}
	on := serve(&Agent{Buffer: &Buffer{}, ChangeCapture: d})
	// checking if each count is there with its value
	for _, want := range []string{"setdrift_agent_change_capture_tracked_objects 0", "setdrift_agent_change_capture_hand_edits_total 3",
		"# TYPE setdrift_agent_change_capture_hand_edits_total counter", "setdrift_agent_change_capture_untracked_total 2"} {
		if !strings.Contains(on, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
	// checking if theyre left out with change capture off
	if off := serve(&Agent{Buffer: &Buffer{}}); strings.Contains(off, "change_capture") {
		t.Error("/metrics serves change capture's counts with it off")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
