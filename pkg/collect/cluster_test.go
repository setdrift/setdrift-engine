// tests metadata-only listing against a fake cluster, which objects get fetched in full and how, and that no stub reaches the snapshot

package collect_test

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	clienttesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// the resources the fake dynamic client serves, for its list kinds
var (
	podsGVR        = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	deploymentsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	replicasetsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}
)

// obj builds a minimal object in namespace shop with a spec marker, owner when set is the controller owner's uid
func obj(apiVersion, kind, name, uid, owner string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace("shop")
	u.SetName(name)
	u.SetUID(types.UID(uid))
	// checking if an owner was given, if so its set as the controller owner
	if owner != "" {
		yes := true
		u.SetOwnerReferences([]metav1.OwnerReference{{Name: "owner", UID: types.UID(owner), Controller: &yes}})
	}
	_ = unstructured.SetNestedField(u.Object, "full", "spec", "marker")
	return u
}

// partial gives back the metadata-only view of u, as the metadata API serves it
func partial(u *unstructured.Unstructured) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{
		TypeMeta:   metav1.TypeMeta{APIVersion: u.GetAPIVersion(), Kind: u.GetKind()},
		ObjectMeta: metav1.ObjectMeta{Namespace: u.GetNamespace(), Name: u.GetName(), UID: u.GetUID(), OwnerReferences: u.GetOwnerReferences()},
	}
}

// newCollector builds a fake cluster with a Deployment, its ReplicaSet, a Succeeded Pod owned by that ReplicaSet, a running Pod with no owner and a Failed Pod with no owner
func newCollector(t *testing.T) (*collect.ClusterCollector, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	deploy := obj("apps/v1", "Deployment", "web", "d1", "")
	rs := obj("apps/v1", "ReplicaSet", "web-abc", "r1", "d1")
	child := obj("v1", "Pod", "web-abc-1", "p1", "r1")
	bare1 := obj("v1", "Pod", "toolbox", "p2", "")
	bare2 := obj("v1", "Pod", "debug", "p3", "")
	phases := map[string]string{"web-abc-1": "Succeeded", "toolbox": "Running", "debug": "Failed"}
	// setting each Pod's phase in its full object
	for _, u := range []*unstructured.Unstructured{child, bare1, bare2} {
		_ = unstructured.SetNestedField(u.Object, phases[u.GetName()], "status", "phase")
	}

	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: []string{"get", "list"}},
			{Name: "pods/log", Kind: "Pod", Namespaced: true, Verbs: []string{"get"}},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: []string{"get", "list"}},
			{Name: "replicasets", Kind: "ReplicaSet", Namespaced: true, Verbs: []string{"get", "list"}},
		}},
	}}}

	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			podsGVR: "PodList", deploymentsGVR: "DeploymentList", replicasetsGVR: "ReplicaSetList",
		}, deploy, rs, child, bare1, bare2)

	scheme := metadatafake.NewTestScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	pods := []*metav1.PartialObjectMetadata{partial(child), partial(bare1), partial(bare2)}
	md := metadatafake.NewSimpleMetadataClient(scheme, partial(rs), pods[0], pods[1], pods[2])
	// the fake ignores field selectors, so this applies status.phase like the API server does
	md.PrependReactor("list", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		sel := a.(clienttesting.ListAction).GetListRestrictions().Fields
		// checking if theres no field selector, if so the fake answers as usual
		if sel == nil || sel.Empty() {
			return false, nil, nil
		}
		list := &metav1.List{}
		// keeping each Pod whose phase matches the selector
		for _, p := range pods {
			// checking if this Pod's phase matches
			if sel.Matches(fields.Set{"status.phase": phases[p.Name]}) {
				list.Items = append(list.Items, runtime.RawExtension{Object: p})
			}
		}
		return true, list, nil
	})

	return &collect.ClusterCollector{Discovery: disc, Dynamic: dyn, Metadata: md}, dyn
}

// summary is what a test checks about one collected object, its name, whether its a stub and whether it has full data
type summary struct {
	// the object's name, what the summaries are sorted by
	name string
	// tells if the object is still a metadata-only stub
	partial bool
	// tells if the object holds the spec marker, so its full data was fetched
	full bool
}

// collectSummary runs c and gives back its objects summarized
func collectSummary(t *testing.T, c *collect.ClusterCollector) []summary {
	t.Helper()
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return summarize(res)
}

// summarize turns a result's objects into summaries sorted by name
func summarize(res *collect.Result) []summary {
	var out []summary
	// summarizing each object
	for _, o := range res.Objects {
		_, full, _ := unstructured.NestedString(o.Object, "spec", "marker")
		out = append(out, summary{name: o.GetName(), partial: o.Partial, full: full})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// want is the expected summary, children of collected objects stay metadata-only and objects with no exported owner are fetched in full
var want = []summary{
	{name: "debug", full: true},
	{name: "toolbox", full: true},
	{name: "web", full: true},
	{name: "web-abc", partial: true},
	{name: "web-abc-1", partial: true},
}

// check that the bare Pods are fetched one GET each and Pods and ReplicaSets are never listed in full
func TestMetadataOnlyHydrateByGet(t *testing.T) {
	c, dyn := newCollector(t)
	got := collectSummary(t, c)
	assertEqual(t, got, want)

	// full data came from one Deployment list plus one GET per bare Pod, Pods and ReplicaSets were never listed in full
	var gets, lists []string
	// sorting each call the fake dynamic client saw into GETs and lists
	for _, a := range dyn.Actions() {
		// checking which verb the call was
		switch a.GetVerb() {
		case "get":
			gets = append(gets, a.GetResource().Resource)
		case "list":
			lists = append(lists, a.GetResource().Resource)
		}
	}
	assertEqual(t, lists, []string{"deployments"})
	assertEqual(t, gets, []string{"pods", "pods"})
}

// clockedDiscovery is discovery that tells the API server's time, as internal/discover's client does from the Date header, its version reads count
type clockedDiscovery struct {
	*fakediscovery.FakeDiscovery
	reads int
}

// ServerVersionWithContext counts the read and gives back the fake's version
func (d *clockedDiscovery) ServerVersionWithContext(ctx context.Context) (*version.Info, error) {
	d.reads++
	return d.FakeDiscovery.ServerVersion()
}

// ServerTime gives back a time one second later per version read, so the time read last is known
func (d *clockedDiscovery) ServerTime() (time.Time, bool) {
	return time.Date(2026, 12, 25, 14, 0, d.reads, 0, time.UTC), true
}

// check that a capture from a cluster says so, and takes the API server's time from a read after the lists, an upper bound for every write time read
func TestServerTimeAfterLists(t *testing.T) {
	c, _ := newCollector(t)
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Live || !res.ServerTime.IsZero() {
		t.Errorf("fake discovery: live %v server time %v, want live with no time", res.Live, res.ServerTime)
	}
	d := &clockedDiscovery{FakeDiscovery: c.Discovery.(*fakediscovery.FakeDiscovery)}
	c.Discovery = d
	res, err = c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if d.reads < 2 || !res.ServerTime.Equal(time.Date(2026, 12, 25, 14, 0, d.reads, 0, time.UTC)) {
		t.Errorf("server time %v after %d reads, want the last read's", res.ServerTime, d.reads)
	}
}

// check that Redact sees each object listed in full as its page arrives, and never a stub filled in later, which the redact stage handles
func TestRedactAsListed(t *testing.T) {
	c, _ := newCollector(t)
	var seen []string
	c.Redact = func(o *resource.Object) { seen = append(seen, o.GetName()) }
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	assertEqual(t, seen, []string{"web"})
	// checking that the stubs were filled in all the same
	if len(res.Objects) != 5 {
		t.Fatalf("got %d objects, want 5", len(res.Objects))
	}
}

// check that when the server refuses one Pod, the other Pods fetched one by one are still exported, only the refused one is dropped with HYDRATE_FAILED
func TestHydrateByGetKeepsFetched(t *testing.T) {
	c, dyn := newCollector(t)
	dyn.PrependReactor("get", "pods", func(a clienttesting.Action) (bool, runtime.Object, error) {
		// refusing the debug Pod only, the toolbox Pod is served as usual
		if a.(clienttesting.GetAction).GetName() == "debug" {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "debug", errors.New("denied"))
		}
		return false, nil, nil
	})
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := summarize(res)
	assertEqual(t, got, []summary{
		{name: "toolbox", full: true},
		{name: "web", full: true},
		{name: "web-abc", partial: true},
		{name: "web-abc-1", partial: true},
	})
	warned := false
	// looking for a HYDRATE_FAILED finding
	for _, f := range res.Findings {
		warned = warned || f.Code == "HYDRATE_FAILED"
	}
	// checking if there was none
	if !warned {
		t.Error("no HYDRATE_FAILED finding for the refused Pod")
	}
}

// check that above HydrateGetLimit the Pods are listed in full instead of fetched one by one
func TestMetadataOnlyHydrateByList(t *testing.T) {
	c, dyn := newCollector(t)
	c.HydrateGetLimit = 1 // two bare Pods exceed it, so Pods are listed in full
	assertEqual(t, collectSummary(t, c), want)

	// checking each call the fake dynamic client saw
	for _, a := range dyn.Actions() {
		// checking if it was a GET, if so the Pods werent listed in full
		if a.GetVerb() == "get" {
			t.Errorf("unexpected GET of %s", a.GetResource().Resource)
		}
	}
}

// check that without a metadata client every object is listed in full
func TestFullListWithoutMetadataClient(t *testing.T) {
	c, _ := newCollector(t)
	c.Metadata = nil
	got := collectSummary(t, c)
	// checking each object summarized
	for _, s := range got {
		// checking if its a stub or lacks full data
		if s.partial || !s.full {
			t.Errorf("%s: want full object, got partial=%v full=%v", s.name, s.partial, s.full)
		}
	}
	// checking if every object was collected
	if len(got) != 5 {
		t.Errorf("got %d objects, want 5", len(got))
	}
}

// assertEqual fails the test unless got and want hold the same items in the same order
func assertEqual[T comparable](t *testing.T, got, want []T) {
	t.Helper()
	// checking if the lengths differ
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// comparing each item in order
	for i := range got {
		// checking if this item differs
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

// check that no metadata-only object reaches the snapshot, ownership drops every one hydrate left partial and snapshot.Build rejects any that remain
func TestPipelineDropsAllPartials(t *testing.T) {
	c, _ := newCollector(t)
	snap, err := pipeline.New(c).Run(context.Background(), snapshot.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	// collecting the names of the resources in the snapshot
	for _, r := range snap.Resources {
		names = append(names, r.Name)
	}
	sort.Strings(names)
	// debug is Failed, so lifecycle skips it
	assertEqual(t, names, []string{"toolbox", "web"})

	// the metadata-only child Pod still counts as terminated
	var msgs []string
	// collecting the TERMINATED_PODS_TO_CLEANUP messages
	for _, f := range snap.Findings {
		// checking if its that finding
		if f.Code == "TERMINATED_PODS_TO_CLEANUP" {
			msgs = append(msgs, f.Message)
		}
	}
	// checking if theres one finding counting both terminated Pods by phase
	if len(msgs) != 1 || !strings.Contains(msgs[0], "2 terminated Pods") || !strings.Contains(msgs[0], "1 Succeeded, 1 Failed") {
		t.Errorf("TERMINATED_PODS_TO_CLEANUP findings = %q", msgs)
	}
}

// check that metadata-only Pods carry their phase when terminated, from the status.phase filtered lists
func TestPodPhasesTagged(t *testing.T) {
	c, _ := newCollector(t)
	res, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// looking for the ReplicaSet's child Pod among the objects
	for _, o := range res.Objects {
		// checking if its another object, if so its skipped
		if o.GetName() != "web-abc-1" {
			continue
		}
		// checking if the Pod was fetched in full, it should have stayed a stub
		if !o.Partial {
			t.Fatal("web-abc-1 should be metadata-only")
		}
		// checking if the stub carries the Succeeded phase
		if phase, _, _ := unstructured.NestedString(o.Object, "status", "phase"); phase != "Succeeded" {
			t.Errorf("web-abc-1 phase = %q, want Succeeded", phase)
		}
		return
	}
	t.Fatal("web-abc-1 not collected")
}

// check that the per-node and Azure-written AKS types are left out, so the agent never lists them or reports them not read
func TestDefaultSkipAKSTypes(t *testing.T) {
	for _, gr := range []schema.GroupResource{
		{Group: "acn.azure.com", Resource: "nodenetworkconfigs"},
		{Group: "multitenancy.acn.azure.com", Resource: "nodeinfo"},
		{Group: "aks.clusterconfig.azure.com", Resource: "extensionconfigs"},
		{Group: "aks.clusterconfig.azure.com", Resource: "configsyncstatuses"},
		// every type of the groups never read, whatever its name, Arc's ExtensionConfigs and AKS's FluxConfigs and linkerd-viz's tap
		{Group: "clusterconfig.azure.com", Resource: "extensionconfigs"},
		{Group: "clusterconfig.azure.com", Resource: "fluxconfigs"},
		{Group: "tap.linkerd.io", Resource: "pods"},
	} {
		if !collect.DefaultSkip(gr) {
			t.Errorf("%s is listed, want it skipped", gr)
		}
	}
	// a group never read is skipped by kind too, as a directory of files is read
	for _, g := range []string{"clusterconfig.azure.com", "tap.linkerd.io"} {
		if !collect.NeverReadGroup(g) || !collect.DefaultSkipKind(schema.GroupKind{Group: g, Kind: "FluxConfig"}) {
			t.Errorf("%s is read, want every type of it skipped", g)
		}
	}
	// OverlayExtensionConfigs and ProvisioningRequests are configuration a team writes, so theyre read
	for _, gr := range []schema.GroupResource{
		{Group: "acn.azure.com", Resource: "overlayextensionconfigs"},
		{Group: "autoscaling.x-k8s.io", Resource: "provisioningrequests"},
	} {
		if collect.DefaultSkip(gr) {
			t.Errorf("%s is skipped, want it read", gr)
		}
	}
}

// check that a live read never lists AKS's ExtensionConfigs, so their protected parameters never reach an export or a snapshot, whatever the credentials may read
func TestExtensionConfigsNeverListed(t *testing.T) {
	ecGVR := schema.GroupVersionResource{Group: "aks.clusterconfig.azure.com", Version: "v1beta1", Resource: "extensionconfigs"}
	ec := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "aks.clusterconfig.azure.com/v1beta1", "kind": "ExtensionConfig",
		"metadata": map[string]any{"name": "flux", "namespace": "flux-system", "uid": "e1"},
		"spec":     map[string]any{"protectedParameters": map[string]any{"dapr.issuer.value": "plainvalue-acme-77"}},
	}}
	web := obj("apps/v1", "Deployment", "web", "d1", "")
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: []string{"get", "list"}},
		}},
		{GroupVersion: "aks.clusterconfig.azure.com/v1beta1", APIResources: []metav1.APIResource{
			{Name: "extensionconfigs", Kind: "ExtensionConfig", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
		}},
	}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{deploymentsGVR: "DeploymentList", ecGVR: "ExtensionConfigList"}, web, ec)
	res, err := (&collect.ClusterCollector{Discovery: disc, Dynamic: dyn}).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// checking that the ExtensionConfig isnt among the objects and the Deployment is, so the read ran
	var names []string
	for _, o := range res.Objects {
		names = append(names, o.GetKind()+"/"+o.GetName())
	}
	if strings.Join(names, " ") != "Deployment/web" {
		t.Errorf("collected %v, want only Deployment/web", names)
	}
	// checking that the type was never even asked for
	for _, a := range dyn.Actions() {
		if a.GetResource().Resource == "extensionconfigs" {
			t.Errorf("the collector called %s on extensionconfigs", a.GetVerb())
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
