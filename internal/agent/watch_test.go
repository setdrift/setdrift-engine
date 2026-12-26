// tests that the watch cache keeps no last-applied annotation, and that the agent's own Secret and status-only changes dont count

package agent

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	metadatafake "k8s.io/client-go/metadata/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// partial takes a kind, namespace, name and annotations and gives back the object's metadata as the metadata client serves it
func partial(kind, ns, name string, ann map[string]string) *metav1.PartialObjectMetadata {
	return &metav1.PartialObjectMetadata{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: kind},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Annotations: ann, ResourceVersion: "1"}}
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
	select {
	case <-w.Changes:
		t.Fatal("the initial list counted as a change")
	case <-time.After(300 * time.Millisecond):
	}
	// a ConfigMap changing is one
	db2 := shopDB.DeepCopy()
	db2.ResourceVersion = "2"
	if _, err := md.Resource(gvr).Namespace("shop").(metadatafake.MetadataClient).UpdateFake(db2, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Changes:
	case <-time.After(5 * time.Second):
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
