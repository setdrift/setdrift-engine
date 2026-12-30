// tests that the watch cache keeps no last-applied annotation, and that the agent's own Secret and status-only changes dont count

package agent

import (
	"context"
	"maps"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// partial takes a kind, namespace, name and annotations and gives back the object's metadata as the metadata client serves it
func partial(kind, ns, name string, ann map[string]string) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: kind},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: ann, ResourceVersion: "1"}}
}

// watching sets w to note each event its handlers take and gives back two checks of Changes that wait on that rather than on a timer
// initial tells if the first list signalled, WaitSynced has every handler take it first, and next waits for the event of the write just made and tells if it signalled
// an informer hands its events over in order and a test writes one object at a time, so each write's event is the next one
func watching(t *testing.T, w *Watcher) (initial, next func() bool) {
	seen := make(chan struct{}, 256)
	w.handled = func() { seen <- struct{}{} }
	signalled := func() bool {
		select {
		case <-w.Changes:
			return true
		default:
			return false
		}
	}
	initial = func() bool {
		for len(seen) > 0 {
			<-seen
		}
		return signalled()
	}
	next = func() bool {
		t.Helper()
		select {
		case <-seen:
		case <-time.After(time.Minute):
			t.Fatal("the watch never handled the write's event")
		}
		return signalled()
	}
	return initial, next
}

// check that an object applied with client-side kubectl apply leaves no last-applied annotation in the cache, and a change to it signals
func TestWatchCache(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// the planted value is made up here, it only has to be found or not
	planted := `{"apiVersion":"v1","kind":"ConfigMap","data":{"password":"` + "teal-" + "lantern-42" + `"}}`
	shopDB := partial("ConfigMap", "shop", "db", map[string]string{lastApplied: planted, "team": "shop"})
	web := partial("ConfigMap", "shop", "web", nil)
	md := metadatafake.NewSimpleMetadataClient(scheme, shopDB, web)
	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: []*metav1.APIResourceList{{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: []string{"get", "list", "watch"}}},
	}}}}
	w := &Watcher{Discovery: disc, Metadata: md, Changes: make(chan struct{}, 1)}
	initial, next := watching(t, w)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.WaitSynced(ctx)
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	items := w.factories[""].ForResource(gvr).Informer().GetStore().List()
	if len(items) != 2 {
		t.Fatalf("%d ConfigMaps in the cache, want 2", len(items))
	}
	for _, it := range items {
		m := it.(*metav1.PartialObjectMetadata)
		if _, ok := m.Annotations[lastApplied]; ok {
			t.Fatalf("the cache kept %s's last-applied annotation", m.Name)
		}
		if m.Name == "db" && m.Annotations["team"] != "shop" {
			t.Fatalf("other annotations were dropped: %v", m.Annotations)
		}
	}
	// the initial list isnt a change
	if initial() {
		t.Fatal("the initial list counted as a change")
	}
	// a ConfigMap changing is one
	db2 := shopDB.DeepCopy()
	db2.ResourceVersion = "2"
	if _, err := md.Resource(gvr).Namespace("shop").(metadatafake.MetadataClient).UpdateFake(db2, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if !next() {
		t.Fatal("a change to a ConfigMap did not count")
	}
}

// check that the capture's limits shape the watch: no Secret watch with NoSecrets, and the excluded namespaces left out of every namespaced watch
func TestWatchLimits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	md := metadatafake.NewSimpleMetadataClient(scheme, partial("ConfigMap", "shop", "settings", nil))
	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: []*metav1.APIResourceList{{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{
			{Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
			{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: []string{"get", "list", "watch"}},
			{Name: "namespaces", Kind: "Namespace", Verbs: []string{"get", "list", "watch"}},
		},
	}}}}
	w := &Watcher{Discovery: disc, Metadata: md, Changes: make(chan struct{}, 1),
		Limits: collect.Limits{NoSecrets: true, ExcludeNamespaces: []string{"vault"}}}
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.WaitSynced(ctx)
	sels := map[string]string{}
	// collecting the selector of each list the informers made
	for _, a := range md.Actions() {
		if l, ok := a.(k8stesting.ListAction); ok {
			sels[l.GetResource().Resource] = l.GetListRestrictions().Fields.String()
		}
	}
	if _, ok := sels["secrets"]; ok {
		t.Fatal("NoSecrets still watched Secrets")
	}
	if sels["configmaps"] != "metadata.namespace!=vault" || sels["namespaces"] != "metadata.name!=vault" {
		t.Fatalf("the watches didn't leave the excluded namespace out: %v", sels)
	}
}

// check that HorizontalPodAutoscalers, ResourceQuotas and hand-made Endpoints and EndpointSlices signal when their spec changes, and status or the controllers' own endpoints dont
// the cache keeps only metadata and a hash of the spec, so it stays as small as the metadata watch
func TestWatchSpecTypes(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	obj := func(apiVersion, kind, name string, labels map[string]any, rest map[string]any) *unstructured.Unstructured {
		u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind,
			"metadata": map[string]any{"name": name, "namespace": "shop", "labels": labels}}}
		maps.Copy(u.Object, rest)
		return u
	}
	hpa := obj("autoscaling/v2", "HorizontalPodAutoscaler", "web", nil, map[string]any{
		"spec":   map[string]any{"minReplicas": int64(2), "maxReplicas": int64(10)},
		"status": map[string]any{"currentReplicas": int64(2)}})
	quota := obj("v1", "ResourceQuota", "shop", nil, map[string]any{
		"spec": map[string]any{"hard": map[string]any{"pods": "50"}}, "status": map[string]any{"used": map[string]any{"pods": "3"}}})
	legacy := obj("v1", "Endpoints", "legacy-db", nil, map[string]any{
		"subsets": []any{map[string]any{"addresses": []any{map[string]any{"ip": "10.0.0.5"}}}}})
	// the endpoints controller's Endpoints for the web Service, without the trigger-time annotation or the 1.33 managed-by label, as on 1.31 and 1.32
	webEndpoints := obj("v1", "Endpoints", "web", nil, map[string]any{
		"subsets": []any{map[string]any{"addresses": []any{map[string]any{"ip": "10.244.1.7"}}}}})
	web := obj("v1", "Service", "web", nil, map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "web"}}})
	legacySvc := obj("v1", "Service", "legacy-db", nil, map[string]any{"spec": map[string]any{"ports": []any{map[string]any{"port": int64(5432)}}}})
	controller := obj("discovery.k8s.io/v1", "EndpointSlice", "web-x7k2p", map[string]any{"endpointslice.kubernetes.io/managed-by": "endpointslice-controller.k8s.io"},
		map[string]any{"addressType": "IPv4", "endpoints": []any{map[string]any{"addresses": []any{"10.244.1.7"}}}})
	gvrs := map[string]schema.GroupVersionResource{
		"hpa":        {Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"},
		"quota":      {Version: "v1", Resource: "resourcequotas"},
		"endpoints":  {Version: "v1", Resource: "endpoints"},
		"controller": {Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"},
	}
	services := schema.GroupVersionResource{Version: "v1", Resource: "services"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		gvrs["hpa"]: "HorizontalPodAutoscalerList", gvrs["quota"]: "ResourceQuotaList", gvrs["endpoints"]: "EndpointsList", gvrs["controller"]: "EndpointSliceList",
		services: "ServiceList",
	}, hpa, quota, legacy, webEndpoints, web, legacySvc, controller)
	scheme := runtime.NewScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	verbs := []string{"get", "list", "watch"}
	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "resourcequotas", Kind: "ResourceQuota", Namespaced: true, Verbs: verbs},
			{Name: "endpoints", Kind: "Endpoints", Namespaced: true, Verbs: verbs},
			{Name: "services", Kind: "Service", Namespaced: true, Verbs: verbs}}},
		{GroupVersion: "autoscaling/v2", APIResources: []metav1.APIResource{{Name: "horizontalpodautoscalers", Kind: "HorizontalPodAutoscaler", Namespaced: true, Verbs: verbs}}},
		{GroupVersion: "discovery.k8s.io/v1", APIResources: []metav1.APIResource{{Name: "endpointslices", Kind: "EndpointSlice", Namespaced: true, Verbs: verbs}}},
	}}}
	w := &Watcher{Discovery: disc, Metadata: metadatafake.NewSimpleMetadataClient(scheme), Dynamic: dyn, Changes: make(chan struct{}, 1)}
	initial, next := watching(t, w)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.WaitSynced(ctx)
	// update takes a step's name, the type and the changed object, writes it and tells if it signalled
	update := func(name, key string, u *unstructured.Unstructured) bool {
		t.Helper()
		if _, err := dyn.Resource(gvrs[key]).Namespace("shop").Update(ctx, u, metav1.UpdateOptions{}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return next()
	}
	set := func(u *unstructured.Unstructured, value any, fields ...string) *unstructured.Unstructured {
		u = u.DeepCopy()
		if err := unstructured.SetNestedField(u.Object, value, fields...); err != nil {
			t.Fatal(err)
		}
		return u
	}
	if initial() {
		t.Fatal("the initial list counted as a change")
	}
	hpa2 := set(hpa, int64(5), "status", "currentReplicas")
	steps := []struct {
		name, key string
		u         *unstructured.Unstructured
		want      bool
	}{
		{"HPA status", "hpa", hpa2, false},
		{"HPA spec", "hpa", set(hpa2, int64(20), "spec", "maxReplicas"), true},
		{"quota status", "quota", set(quota, "4", "status", "used", "pods"), false},
		{"quota spec", "quota", set(quota, "80", "spec", "hard", "pods"), true},
		{"hand-made Endpoints", "endpoints", set(legacy, []any{map[string]any{"addresses": []any{map[string]any{"ip": "10.0.0.6"}}}}, "subsets"), true},
		{"the controller's EndpointSlice", "controller", set(controller, []any{map[string]any{"addresses": []any{"10.244.2.9"}}}, "endpoints"), false},
		{"the endpoints controller's Endpoints", "endpoints", set(webEndpoints, []any{map[string]any{"addresses": []any{map[string]any{"ip": "10.244.2.9"}}}}, "subsets"), false},
	}
	for _, st := range steps {
		if got := update(st.name, st.key, st.u); got != st.want {
			t.Errorf("%s: signalled %v, want %v", st.name, got, st.want)
		}
	}
	// a delete of an object a person wrote signals, one of the controller's doesnt
	for _, del := range []struct {
		key, name string
		want      bool
	}{{"hpa", "web", true}, {"endpoints", "web", false}, {"endpoints", "legacy-db", true}} {
		if err := dyn.Resource(gvrs[del.key]).Namespace("shop").Delete(ctx, del.name, metav1.DeleteOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := next(); got != del.want {
			t.Errorf("deleting %s %s signalled %v, want %v", del.key, del.name, got, del.want)
		}
	}
	// the cache holds metadata and the hash, no spec or status
	for key, gvr := range gvrs {
		inf, ok := w.specInformer(gvr)
		if !ok {
			t.Fatalf("%s isn't watched", key)
		}
		for _, it := range inf.GetStore().List() {
			m, ok := it.(*metav1.PartialObjectMetadata)
			if !ok || m.Annotations[specHashKey] == "" {
				t.Fatalf("%s: the cache holds %T without a spec hash", key, it)
			}
		}
	}
}

// check that a Pod without a generation counts only metadata changes, so its status updates dont
func TestChangedMetadata(t *testing.T) {
	meta := func(rv string, labels map[string]string) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{ResourceVersion: rv, Labels: labels}}
	}
	if changedMetadata(meta("1", nil), meta("2", nil)) {
		t.Error("a status-only Pod update counted")
	}
	if !changedMetadata(meta("1", nil), meta("2", map[string]string{"app": "web"})) {
		t.Error("a Pod label change did not count")
	}
}

// check which updates count as changes
func TestChanged(t *testing.T) {
	meta := func(gen int64, rv string, labels map[string]string) *metav1.PartialObjectMetadata {
		return &metav1.PartialObjectMetadata{ObjectMeta: metav1.ObjectMeta{Generation: gen, ResourceVersion: rv, Labels: labels}}
	}
	cases := []struct {
		name     string
		old, cur any
		want     bool
	}{
		{"status only", meta(2, "1", nil), meta(2, "2", nil), false},
		{"spec", meta(2, "1", nil), meta(3, "2", nil), true},
		{"labels", meta(2, "1", nil), meta(2, "2", map[string]string{"app": "web"}), true},
		{"no generation, like a ConfigMap", meta(0, "1", nil), meta(0, "2", nil), true},
		{"resync", meta(0, "1", nil), meta(0, "1", nil), false},
	}
	for _, c := range cases {
		if got := changed(c.old, c.cur); got != c.want {
			t.Errorf("%s: changed %v, want %v", c.name, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
