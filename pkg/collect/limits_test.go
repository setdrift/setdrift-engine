// tests the capture limits against a fake cluster, that what they leave out is never requested or never kept, and that the snapshot says so

package collect_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	metadatafake "k8s.io/client-go/metadata/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fakeValue is the obviously fake credential the tests put in Secrets and ConfigMaps, it must never reach a collected object
const fakeValue = "Hunter2Hunter2"

// the types the limit tests serve
var (
	secretType      = apiType{"v1", "secrets", "Secret", true}
	limitTypes      = []apiType{namespaceType, configMapType, secretType, clusterRole}
	errValueSurvive = "a value the limits leave out is still in the collected objects" // never the value itself
)

// helmRecord builds Helm's release record for release web, revision 3, chart shop 1.2.0, with fakeValue in its values and manifest, as Helm stores it
func helmRecord(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	rel, err := json.Marshal(map[string]any{
		"name": "web", "namespace": "shop", "version": 3,
		"info":     map[string]any{"status": "deployed"},
		"chart":    map[string]any{"metadata": map[string]any{"name": "shop", "version": "1.2.0", "appVersion": "4.5"}},
		"config":   map[string]any{"password": fakeValue},
		"manifest": "password: " + fakeValue,
	})
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write(rel)
	_ = zw.Close()
	u := owned("v1", "Secret", "sh.helm.release.v1.web.v3", "h1", nil)
	u.Object["type"] = "helm.sh/release.v1"
	u.SetLabels(map[string]string{"owner": "helm", "name": "web", "status": "deployed", "version": "3"})
	inner := base64.StdEncoding.EncodeToString(gz.Bytes())
	u.Object["data"] = map[string]any{"release": base64.StdEncoding.EncodeToString([]byte(inner))}
	return u
}

// limitObjects gives back a Namespace shop and vault, an Opaque Secret and a ConfigMap in shop and in vault, Helm's record in shop and a ClusterRole
// every value is fakeValue, and the shop Secret carries a last-applied annotation holding it, as kubectl apply leaves
func limitObjects(t *testing.T) []*unstructured.Unstructured {
	t.Helper()
	var out []*unstructured.Unstructured
	// building the objects of both namespaces
	for _, ns := range []string{"shop", "vault"} {
		n := owned("v1", "Namespace", ns, "ns-"+ns, nil)
		sec := owned("v1", "Secret", "db", "s-"+ns, nil)
		sec.SetNamespace(ns)
		sec.Object["type"] = "Opaque"
		sec.Object["data"] = map[string]any{"password": base64.StdEncoding.EncodeToString([]byte(fakeValue))}
		sec.SetAnnotations(map[string]string{"kubectl.kubernetes.io/last-applied-configuration": `{"data":{"password":"` + fakeValue + `"}}`})
		cm := owned("v1", "ConfigMap", "settings", "c-"+ns, nil)
		cm.SetNamespace(ns)
		cm.Object["data"] = map[string]any{"PGPASSWORD": fakeValue}
		cm.Object["binaryData"] = map[string]any{"key.bin": base64.StdEncoding.EncodeToString([]byte(fakeValue))}
		out = append(out, n, sec, cm)
	}
	return append(out, helmRecord(t), owned("rbac.authorization.k8s.io/v1", "ClusterRole", "reader", "cr1", nil))
}

// limitCollector builds a collector over limitObjects with the limits, a metadata client serving the same objects with field selectors applied
func limitCollector(t *testing.T, l collect.Limits) (*collect.ClusterCollector, *clienttesting.Fake, *clienttesting.Fake) {
	t.Helper()
	objs := limitObjects(t)
	disc, dyn := fakeCluster(limitTypes, objs...)
	scheme := metadatafake.NewTestScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	var metas []runtime.Object
	types := map[string]string{}
	// building the metadata view of each object, as the metadata API serves it, annotations included
	for _, u := range objs {
		p := &metav1.PartialObjectMetadata{
			TypeMeta:   metav1.TypeMeta{APIVersion: u.GetAPIVersion(), Kind: u.GetKind()},
			ObjectMeta: metav1.ObjectMeta{Namespace: u.GetNamespace(), Name: u.GetName(), UID: u.GetUID(), Labels: u.GetLabels(), Annotations: u.GetAnnotations()},
		}
		// checking if its a Secret, if so it gets managed fields naming its data key, and its type is kept for the field selector
		if u.GetKind() == "Secret" {
			p.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubectl", Operation: metav1.ManagedFieldsOperationUpdate,
				FieldsType: "FieldsV1", FieldsV1: &metav1.FieldsV1{Raw: []byte(`{"f:data":{"f:password":{}}}`)}}}
			types[u.GetName()], _ = u.Object["type"].(string)
		}
		metas = append(metas, p)
	}
	md := metadatafake.NewSimpleMetadataClient(scheme, metas...)
	// the fake ignores field selectors, so this applies type= and metadata.namespace!= like the API server does
	md.PrependReactor("list", "secrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
		sel := a.(clienttesting.ListAction).GetListRestrictions().Fields
		list := &metav1.List{}
		// keeping each Secret the selector matches
		for _, m := range metas {
			p := m.(*metav1.PartialObjectMetadata)
			// checking if its a Secret the selector matches
			if p.Kind == "Secret" && (sel == nil || sel.Matches(fields.Set{"type": types[p.Name], "metadata.namespace": p.Namespace})) {
				list.Items = append(list.Items, runtime.RawExtension{Object: p})
			}
		}
		return true, list, nil
	})
	return &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Metadata: md, Limits: l}, &dyn.Fake, &md.Fake
}

// lists gives back the resources listed through a fake client, each with its field selector
func lists(f *clienttesting.Fake) map[string][]string {
	out := map[string][]string{}
	// going through the actions, keeping the lists
	for _, a := range f.Actions() {
		// checking if its a list, if so its resource and selector are kept
		if l, ok := a.(clienttesting.ListAction); ok {
			sel := ""
			if f := l.GetListRestrictions().Fields; f != nil {
				sel = f.String()
			}
			out[l.GetResource().Resource] = append(out[l.GetResource().Resource], sel)
		}
	}
	return out
}

// hasValue tells if fakeValue, plain or in base64, is anywhere in the objects of a kind, any kind when kind is empty
func hasValue(t *testing.T, res *collect.Result, kind string) bool {
	t.Helper()
	enc := base64.StdEncoding.EncodeToString([]byte(fakeValue))
	// going through every object of the kind
	for _, o := range res.Objects {
		if kind != "" && o.GetKind() != kind {
			continue
		}
		b, err := json.Marshal(o.Object)
		if err != nil {
			t.Fatal(err)
		}
		// checking if the value is there in either form
		if bytes.Contains(b, []byte(fakeValue)) || bytes.Contains(b, []byte(enc)) {
			return true
		}
	}
	return false
}

// find gives back the collected object of a kind, namespace and name, nil when there is none
func find(res *collect.Result, kind, ns, name string) *unstructured.Unstructured {
	// going through the objects
	for _, o := range res.Objects {
		if o.GetKind() == kind && o.GetNamespace() == ns && o.GetName() == name {
			return o.Unstructured
		}
	}
	return nil
}

// limitedFinding tells if the result carries the READ_LIMITED finding
func limitedFinding(res *collect.Result) bool {
	return slices.ContainsFunc(res.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.Code == collect.ReadLimited })
}

// check that no limits change nothing: Secrets are read in full and there's no READ_LIMITED finding
func TestNoLimits(t *testing.T) {
	c, dyn, _ := limitCollector(t, collect.Limits{})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !hasValue(t, res, "") {
		t.Fatal("without limits the collector should still read values, the redactor drops them")
	}
	if limitedFinding(res) {
		t.Fatal("a READ_LIMITED finding without limits")
	}
	if len(lists(dyn)["secrets"]) == 0 {
		t.Fatal("Secrets were not listed without limits")
	}
}

// check that secrets=none never lists or gets a Secret through either client, and records Secrets as unread
func TestSecretsNone(t *testing.T) {
	c, dyn, md := limitCollector(t, collect.Limits{Secrets: collect.SecretNone})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking every action on both clients for a Secret
	for _, f := range []*clienttesting.Fake{dyn, md} {
		for _, a := range f.Actions() {
			if a.GetResource().Resource == "secrets" {
				t.Fatalf("secrets=none made a %s request for Secrets", a.GetVerb())
			}
		}
	}
	if find(res, "Secret", "shop", "db") != nil {
		t.Fatal("secrets=none collected a Secret")
	}
	if !slices.ContainsFunc(res.Scope.GetUnread(), func(u *snapshotv1alpha1.Unread) bool { return u.Kind == "Secret" && u.Namespace == "" }) {
		t.Fatal("secrets=none didn't record Secrets as unread, so a diff would count them as deleted")
	}
	if !limitedFinding(res) {
		t.Fatal("secrets=none gave no READ_LIMITED finding")
	}
}

// check that NoHelmDecode never decodes a release record: its data is gone as its read, and the release comes from its labels, without the chart
func TestNoHelmDecode(t *testing.T) {
	c, _, _ := limitCollector(t, collect.Limits{NoHelmDecode: true})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rec := find(res, "Secret", "shop", "sh.helm.release.v1.web.v3")
	if rec == nil {
		t.Fatal("the release record wasn't collected")
	}
	if _, ok := rec.Object["data"]; ok {
		t.Fatal("NoHelmDecode kept the release record's data")
	}
	s, err := pipeline.New(c).Run(context.Background(), snapshot.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	rel := s.GetInventory().GetHelmReleases()
	if len(rel) != 1 || rel[0].Name != "web" || rel[0].Revision != 3 || rel[0].Chart != "" {
		t.Fatalf("NoHelmDecode should give the release from labels, without the chart: %v", rel)
	}
	// the other Secrets are still read as before, the redactor drops their values
	if find(res, "Secret", "shop", "db") == nil {
		t.Fatal("NoHelmDecode dropped another Secret")
	}
}

// check that secrets=metadata lists Secrets only through the metadata API, sets their type, drops the last-applied annotation and the managed fields' keys,
// marks each as not read, and reads Helm's release from its labels
func TestSecretsMetadata(t *testing.T) {
	c, dyn, md := limitCollector(t, collect.Limits{Secrets: collect.SecretMetadata})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking the full client never touched a Secret
	for _, a := range dyn.Actions() {
		if a.GetResource().Resource == "secrets" {
			t.Fatalf("secrets=metadata made a full %s request for Secrets", a.GetVerb())
		}
	}
	if sels := lists(md)["secrets"]; !slices.Contains(sels, "") || !slices.Contains(sels, "type=Opaque") || !slices.Contains(sels, "type=helm.sh/release.v1") {
		t.Fatalf("secrets=metadata didn't list every Secret and each type: %v", sels)
	}
	// checking each Secret
	for _, o := range res.Objects {
		if o.GetKind() != "Secret" {
			continue
		}
		if _, ok := o.Object["data"]; ok {
			t.Fatal("secrets=metadata kept a data field")
		}
		if _, ok := o.GetAnnotations()["kubectl.kubernetes.io/last-applied-configuration"]; ok {
			t.Fatal("secrets=metadata kept the last-applied annotation")
		}
		for _, m := range o.GetManagedFields() {
			if m.FieldsV1 != nil {
				t.Fatal("secrets=metadata kept managed fields naming the data keys")
			}
		}
		if len(o.Redactions) != 1 || o.Redactions[0].Reason != snapshotv1alpha1.RedactionReason_REDACTION_REASON_NOT_READ {
			t.Fatalf("%s has no NOT_READ redaction: %v", o.Ref(), o.Redactions)
		}
	}
	if sec := find(res, "Secret", "shop", "db"); sec == nil || sec.Object["type"] != "Opaque" {
		t.Fatal("secrets=metadata lost the Secret or its type")
	}
	if hasValue(t, res, "Secret") {
		t.Fatal(errValueSurvive)
	}
	s, err := pipeline.New(c).Run(context.Background(), snapshot.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	rel := s.GetInventory().GetHelmReleases()
	if len(rel) != 1 || rel[0].Name != "web" || rel[0].Revision != 3 || rel[0].Chart != "" {
		t.Fatalf("secrets=metadata should give the release from labels, without the chart: %v", rel)
	}
}

// check that configmaps=keys keeps ConfigMap keys with empty values, each recorded as not read
func TestConfigMapsKeys(t *testing.T) {
	c, _, _ := limitCollector(t, collect.Limits{ConfigMaps: collect.ConfigMapKeys})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cm := find(res, "ConfigMap", "shop", "settings")
	if cm == nil {
		t.Fatal("configmaps=keys dropped the ConfigMap")
	}
	if v, ok := cm.Object["data"].(map[string]any)["PGPASSWORD"]; !ok || v != "" {
		t.Fatal("configmaps=keys lost the key or kept the value")
	}
	if v := cm.Object["binaryData"].(map[string]any)["key.bin"]; v != "" {
		t.Fatal("configmaps=keys kept a binaryData value")
	}
	// checking the redactions on the ConfigMap
	for _, o := range res.Objects {
		if o.Unstructured == cm {
			paths := []string{}
			for _, r := range o.Redactions {
				if r.Reason == snapshotv1alpha1.RedactionReason_REDACTION_REASON_NOT_READ {
					paths = append(paths, r.Path)
				}
			}
			if !slices.Equal(paths, []string{"data.PGPASSWORD", "binaryData.key.bin"}) {
				t.Fatalf("configmaps=keys recorded %v as not read", paths)
			}
		}
	}
}

// check that an excluded namespace is left out of every request with a field selector, its objects dropped even when a server ignores it, and recorded as unread
func TestExcludeNamespaces(t *testing.T) {
	c, dyn, _ := limitCollector(t, collect.Limits{ExcludeNamespaces: []string{"vault"}})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := lists(dyn)
	// checking each list carries the right selector for its type
	want := map[string]string{"secrets": "metadata.namespace!=vault", "configmaps": "metadata.namespace!=vault", "namespaces": "metadata.name!=vault", "clusterroles": ""}
	for r, sel := range want {
		if !slices.Contains(got[r], sel) {
			t.Errorf("%s was listed with %q, want %q", r, got[r], sel)
		}
	}
	// the fake ignores selectors, so the collector must drop what the server sent anyway
	for _, o := range res.Objects {
		if o.GetNamespace() == "vault" || (o.GetKind() == "Namespace" && o.GetName() == "vault") {
			t.Fatalf("%s was collected from an excluded namespace", o.Ref())
		}
	}
	if !slices.ContainsFunc(res.Scope.GetUnread(), func(u *snapshotv1alpha1.Unread) bool {
		return u.Namespace == "vault" && u.Kind == snapshot.UnreadAllKinds
	}) {
		t.Fatal("the excluded namespace isn't recorded as unread")
	}
}

// check that a type whose server refuses the exclusion selector is listed again without it, and the excluded namespace's objects are still dropped
func TestExcludeSelectorRefused(t *testing.T) {
	c, dyn, _ := limitCollector(t, collect.Limits{ExcludeNamespaces: []string{"vault"}})
	dyn.PrependReactor("list", "configmaps", func(a clienttesting.Action) (bool, runtime.Object, error) {
		// checking if the list carries a selector, if so its refused as a server that doesnt serve the field would
		if f := a.(clienttesting.ListAction).GetListRestrictions().Fields; f != nil && !f.Empty() {
			return true, nil, apierrors.NewBadRequest("field label not supported: metadata.namespace")
		}
		return false, nil, nil
	})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if find(res, "ConfigMap", "shop", "settings") == nil {
		t.Fatal("the ConfigMaps weren't listed again without the selector")
	}
	if find(res, "ConfigMap", "vault", "settings") != nil {
		t.Fatal("the excluded namespace's ConfigMap was kept")
	}
	if slices.ContainsFunc(res.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.Code == "LIST_FAILED" }) {
		t.Fatal("the refused selector left a LIST_FAILED finding")
	}
}

// check that an excluded kind, written in any case, is never listed and is recorded as unread with the kind discovery gives
func TestExcludeKinds(t *testing.T) {
	kinds, err := collect.ParseKinds([]string{"configmap", "ClusterRole.rbac.authorization.k8s.io"})
	if err != nil {
		t.Fatal(err)
	}
	c, dyn, _ := limitCollector(t, collect.Limits{ExcludeKinds: kinds})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := lists(dyn)
	if len(got["configmaps"]) > 0 || len(got["clusterroles"]) > 0 {
		t.Fatalf("an excluded kind was listed: %v", got)
	}
	unread := res.Scope.GetUnread()
	if !slices.ContainsFunc(unread, func(u *snapshotv1alpha1.Unread) bool { return u.Kind == "ConfigMap" }) ||
		!slices.ContainsFunc(unread, func(u *snapshotv1alpha1.Unread) bool {
			return u.Kind == "ClusterRole" && u.Group == "rbac.authorization.k8s.io"
		}) {
		t.Fatalf("the excluded kinds aren't recorded as unread: %v", unread)
	}
}

// check the flag parsers take what the chart writes and refuse the rest
func TestParseLimits(t *testing.T) {
	for _, m := range []string{"values", "metadata", "none"} {
		if _, err := collect.ParseSecretMode(m); err != nil {
			t.Errorf("secrets %q: %v", m, err)
		}
	}
	for _, m := range []string{"off", "keys", "names"} {
		if _, err := collect.ParseSecretMode(m); err == nil {
			t.Errorf("secrets %s was taken", m)
		}
	}
	if _, err := collect.ParseConfigMapMode("names"); err == nil {
		t.Error("configmaps names was taken")
	}
	if _, err := collect.ParseNamespaces([]string{"Shop_1"}); err == nil {
		t.Error("a bad namespace name was taken")
	}
	if _, err := collect.ParseKinds([]string{"cert-manager.io"}); err == nil {
		t.Error("a group without a kind was taken")
	}
	got, err := collect.ParseKinds([]string{"Certificate.cert-manager.io"})
	if err != nil || got[0] != (schema.GroupKind{Group: "cert-manager.io", Kind: "Certificate"}) {
		t.Errorf("Certificate.cert-manager.io gave %v, %v", got, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
