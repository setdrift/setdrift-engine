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

// check that a Secret applied with client-side kubectl apply leaves no last-applied annotation in the cache, and the agent's own Secret doesnt signal a change
func TestWatchCache(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	scheme := runtime.NewScheme()
	if err := metav1.AddMetaToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	// the planted value is made up here, it only has to be found or not
	planted := `{"apiVersion":"v1","kind":"Secret","stringData":{"password":"` + "teal-" + "lantern-42" + `"}}`
	shopDB := partial("Secret", "shop", "db", map[string]string{lastApplied: planted, "team": "shop"})
	own := partial("Secret", "setdrift-agent", "setdrift-agent-key", nil)
	md := metadatafake.NewSimpleMetadataClient(scheme, shopDB, own)
	disc := &fakediscovery.FakeDiscovery{Fake: &k8stesting.Fake{Resources: []*metav1.APIResourceList{{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{{Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: []string{"get", "list", "watch"}}},
	}}}}
	w := &Watcher{Discovery: disc, Metadata: md, Changes: make(chan struct{}, 1), KeySecretNamespace: "setdrift-agent", KeySecretName: "setdrift-agent-key"}
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	w.WaitSynced(ctx)
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	items := w.factories[""].ForResource(gvr).Informer().GetStore().List()
	if len(items) != 2 {
		t.Fatalf("%d Secrets in the cache, want 2", len(items))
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
	// the agent updating its own Secret isnt a change
	own2 := own.DeepCopy()
	own2.ResourceVersion = "2"
	if _, err := md.Resource(gvr).Namespace("setdrift-agent").(metadatafake.MetadataClient).UpdateFake(own2, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Changes:
		t.Fatal("the agent's own Secret counted as a change")
	case <-time.After(300 * time.Millisecond):
	}
	// another Secret changing is one
	db2 := shopDB.DeepCopy()
	db2.ResourceVersion = "2"
	if _, err := md.Resource(gvr).Namespace("shop").(metadatafake.MetadataClient).UpdateFake(db2, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-w.Changes:
	case <-time.After(5 * time.Second):
		t.Fatal("a change to another Secret did not count")
	}
}

// check that the capture's limits shape the watch: no Secret watch with secrets=none, and the excluded namespaces left out of every namespaced watch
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
		Limits: collect.Limits{Secrets: collect.SecretNone, ExcludeNamespaces: []string{"vault"}}}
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
		t.Fatal("secrets=none still watched Secrets")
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
