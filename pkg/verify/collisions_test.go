// tests that verify lists what a cluster already has of an export not applied to it yet, and says when it has none of it

package verify

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
)

// object takes an apiVersion, a kind, a namespace and a name and builds an object, namespace empty for a cluster-scoped one
func object(apiVersion, kind, ns, name string) *unstructured.Unstructured {
	md := map[string]any{"name": name}
	if ns != "" {
		md["namespace"] = ns
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}}
}

// check that on another cluster, part way, each object already there that differs is listed in its group, with the namespace holding one, and an unchanged object isnt
func TestCollisionsBeforeApply(t *testing.T) {
	objs := []*unstructured.Unstructured{
		object("v1", "Namespace", "", "shop"),
		object("apiextensions.k8s.io/v1", "CustomResourceDefinition", "", "widgets.acme.io"),
		object("admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration", "", "shop-guard"),
		object("storage.k8s.io/v1", "StorageClass", "", "fast"),
		object("v1", "ConfigMap", "shop", "settings"),
		object("v1", "ConfigMap", "shop", "same"),
		object("v1", "ConfigMap", "shop", "fresh"),
	}
	live := make([]*unstructured.Unstructured, len(objs))
	diffs := make([]*Diff, len(objs))
	// every object is there but the last, the namespace and same are unchanged, the StorageClass is refused
	for i, o := range objs[:6] {
		live[i] = o.DeepCopy()
	}
	diffs[1], diffs[2], diffs[4] = &Diff{Kind: KindChanged}, &Diff{Kind: KindChanged}, &Diff{Kind: KindChanged}
	diffs[3] = &Diff{Kind: KindRejected}
	diffs[6] = &Diff{Kind: KindNotInCluster}

	// invoking collisions, its defined in collisions.go
	st := DryRunVerifier{OtherCluster: true}.collisions(context.Background(), objs, live, diffs)
	if st.none || st.unread != 0 {
		t.Fatalf("a cluster with some of the export, all read, isn't one with none of it: %+v", st)
	}
	want := []Collision{
		{Ref: "Namespace shop", Group: CollisionNamespace, Name: "shop"},
		{Ref: "apiextensions.k8s.io/CustomResourceDefinition widgets.acme.io", Group: CollisionCRD, Name: "widgets.acme.io", Changes: true},
		{Ref: "admissionregistration.k8s.io/ValidatingWebhookConfiguration shop-guard", Group: CollisionWebhook, Name: "shop-guard", Changes: true},
		{Ref: "storage.k8s.io/StorageClass fast", Group: CollisionStorageClass, Name: "fast", Refused: true},
		{Ref: "ConfigMap shop/settings", Group: CollisionObject, Name: "shop/settings", Changes: true},
	}
	if len(st.found) != len(want) {
		t.Fatalf("got %+v, want %+v", st.found, want)
	}
	for i := range want {
		if st.found[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, st.found[i], want[i])
		}
	}

	// the export's own cluster, or a cluster with all of it, has nothing to collide with
	if st := (DryRunVerifier{}).collisions(context.Background(), objs, live, diffs); st.found != nil {
		t.Errorf("the export's own cluster must list nothing: %+v", st.found)
	}
	all := append([]*unstructured.Unstructured{}, live...)
	all[6] = objs[6].DeepCopy()
	if st := (DryRunVerifier{OtherCluster: true}).collisions(context.Background(), objs, all, make([]*Diff, len(objs))); st.found != nil || st.none {
		t.Errorf("a cluster with all of the export is restored, nothing collides: %+v", st)
	}
}

// listCluster is a fakeCluster that can also list, it serves the objects set for a resource and namespace, or the error set
type listCluster struct {
	fakeCluster
	// the objects by resource and namespace, like configmaps/shop
	items map[string][]*unstructured.Unstructured
	// the error every list gives back, nil for none
	err error
}

// List takes a resource type and a namespace and gives back copies of the objects set for them, or the error set, for Lister
func (c listCluster) List(_ context.Context, gvr schema.GroupVersionResource, ns string, _ int64) ([]unstructured.Unstructured, error) {
	// checking if lists fail
	if c.err != nil {
		return nil, c.err
	}
	var out []unstructured.Unstructured
	// copying each object set for this resource and namespace
	for _, o := range c.items[gvr.Resource+"/"+ns] {
		out = append(out, *o.DeepCopy())
	}
	return out, nil
}

// check that a namespace is listed only when it holds objects the export doesnt have, a partial restore and a re-export after one list nothing, whenever the namespace was created
func TestCollisionsPartRestore(t *testing.T) {
	exported := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	objs := []*unstructured.Unstructured{
		object("v1", "Namespace", "", "shop"),
		object("apps/v1", "Deployment", "shop", "web"),
		object("v1", "ConfigMap", "shop", "settings"),
	}
	m := meta.NewDefaultRESTMapper(nil)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "Namespace"}, meta.RESTScopeRoot)
	m.Add(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}, meta.RESTScopeNamespace)
	m.Add(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, meta.RESTScopeNamespace)
	// the cluster publishes kube-root-ca.crt in every namespace, and a ConfigMap with a controller owner belongs to that owner
	owned := object("v1", "ConfigMap", "shop", "web-generated")
	owned.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "u1", Controller: ptr.To(true)}})
	system := []*unstructured.Unstructured{object("v1", "ConfigMap", "shop", "kube-root-ca.crt"), owned}
	theirs := object("v1", "ConfigMap", "shop", "theirs")

	// the restore applied the namespace and web, both clean, and not settings yet
	live := []*unstructured.Unstructured{objs[0].DeepCopy(), objs[1].DeepCopy(), nil}
	diffs := []*Diff{nil, nil, {Kind: KindNotInCluster}}
	cluster := listCluster{items: map[string][]*unstructured.Unstructured{"configmaps/shop": system, "deployments/shop": {objs[1]}}}
	v := DryRunVerifier{OtherCluster: true, ExportedAt: exported, Cluster: cluster, Mapper: m}
	// a partial restore, its namespace made after the export, and a re-export after it, its namespace made before the new export, list nothing
	for _, created := range []time.Time{exported.Add(time.Hour), exported.Add(-time.Hour)} {
		live[0].SetCreationTimestamp(metav1.NewTime(created))
		// invoking collisions, its defined in collisions.go
		if st := v.collisions(context.Background(), objs, live, diffs); len(st.found) != 0 || st.none {
			t.Errorf("a namespace holding only the export's clean objects, created %v, must list nothing: %+v", created, st)
		}
	}

	// a namespace made after the export, holding someone else's ConfigMap and none of the export's objects, was there before the restore
	live[0].SetCreationTimestamp(metav1.NewTime(exported.Add(time.Hour)))
	live[1], diffs[1] = nil, &Diff{Kind: KindNotInCluster}
	v.Cluster = listCluster{items: map[string][]*unstructured.Unstructured{"configmaps/shop": append([]*unstructured.Unstructured{theirs}, system...)}}
	if st := v.collisions(context.Background(), objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" || st.found[0].Changes {
		t.Errorf("a namespace holding an object the export doesnt have must be listed, unchanged: %+v", st.found)
	}
	// someone else's Deployment counts the same, its type is one the export has there
	v.Cluster = listCluster{items: map[string][]*unstructured.Unstructured{"configmaps/shop": system, "deployments/shop": {object("apps/v1", "Deployment", "shop", "api")}}}
	if st := v.collisions(context.Background(), objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" {
		t.Errorf("a namespace holding a Deployment the export doesnt have must be listed: %+v", st.found)
	}
	// a namespace whose objects cant be listed cant be told apart from one holding someone else's, so its listed
	v.Cluster = listCluster{err: errors.New("forbidden")}
	if st := v.collisions(context.Background(), objs, live, diffs); len(st.found) != 1 || st.found[0].Ref != "Namespace shop" {
		t.Errorf("a namespace that cant be listed must be listed: %+v", st.found)
	}
}

// check that an object that couldnt be read keeps the target from being called empty, and is counted
func TestCollisionsUnread(t *testing.T) {
	objs := []*unstructured.Unstructured{object("v1", "ConfigMap", "shop", "a"), object("v1", "ConfigMap", "shop", "b"), object("v1", "ConfigMap", "shop", "c")}
	live := make([]*unstructured.Unstructured, len(objs))
	diffs := []*Diff{{Kind: KindNotInCluster}, {Kind: KindNotChecked}, {Kind: KindRejected}}
	// invoking collisions, its defined in collisions.go
	st := DryRunVerifier{OtherCluster: true}.collisions(context.Background(), objs, live, diffs)
	if st.none || st.unread != 2 || len(st.found) != 0 {
		t.Errorf("a refused get and a failed one must leave the target unknown, 2 unread: %+v", st)
	}
}

// check that Verify on another cluster with none of the export says so, and lists a changed ConfigMap when the cluster has part of it
func TestVerifyEmptyAndPartTarget(t *testing.T) {
	repo := writeRepo(t, map[string]string{
		"clusters/c/kustomization.yaml":                 kustomization("namespaces/shop"),
		"clusters/c/namespaces/shop/kustomization.yaml": kustomization("configmap/a.yaml", "configmap/b.yaml"),
		"clusters/c/namespaces/shop/configmap/a.yaml":   manifest("ConfigMap", "a"),
		"clusters/c/namespaces/shop/configmap/b.yaml":   manifest("ConfigMap", "b"),
	})
	root := filepath.Join(repo, "clusters", "c")
	// invoking Verify on an empty cluster, its defined in dryrun.go
	report, err := DryRunVerifier{Cluster: fakeCluster{}, Mapper: mapper(), OtherCluster: true}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if !report.NoneInCluster || len(report.Collisions) != 0 {
		t.Errorf("an empty target must say none of the export is there: none %v, collisions %+v", report.NoneInCluster, report.Collisions)
	}
	// the cluster has a with another value, and not b
	cluster := fakeCluster{live: map[string]*unstructured.Unstructured{"a": cm("a", "other", "1")}, results: map[string]*unstructured.Unstructured{"a": cm("a", "v", "1")}}
	report, err = DryRunVerifier{Cluster: cluster, Mapper: mapper(), OtherCluster: true}.Verify(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if report.NoneInCluster || len(report.Collisions) != 1 || report.Collisions[0].Ref != "ConfigMap shop/a" || !report.Collisions[0].Changes {
		t.Errorf("a changed object already there must be listed as a collision: %+v", report.Collisions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
