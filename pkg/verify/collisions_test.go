// tests that verify lists what a cluster already has of an export not applied to it yet, and says when it has none of it

package verify

import (
	"context"
	"path/filepath"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// object takes an apiVersion, a kind, a namespace and a name and builds an object, namespace empty for a cluster-scoped one
func object(apiVersion, kind, ns, name string) *unstructured.Unstructured {
	md := map[string]any{"name": name}
	if ns != "" {
		md["namespace"] = ns
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": md}}
}

// check that on another cluster, part way, each object already there is listed in its group, a namespace even unchanged, and an unchanged object isnt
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
	found, none := DryRunVerifier{OtherCluster: true}.collisions(objs, live, diffs)
	if none {
		t.Fatal("a cluster with some of the export isn't one with none of it")
	}
	want := []Collision{
		{Ref: "Namespace shop", Group: CollisionNamespace, Name: "shop"},
		{Ref: "apiextensions.k8s.io/CustomResourceDefinition widgets.acme.io", Group: CollisionCRD, Name: "widgets.acme.io", Changes: true},
		{Ref: "admissionregistration.k8s.io/ValidatingWebhookConfiguration shop-guard", Group: CollisionWebhook, Name: "shop-guard", Changes: true},
		{Ref: "storage.k8s.io/StorageClass fast", Group: CollisionStorageClass, Name: "fast", Changes: true},
		{Ref: "ConfigMap shop/settings", Group: CollisionObject, Name: "shop/settings", Changes: true},
	}
	if len(found) != len(want) {
		t.Fatalf("got %+v, want %+v", found, want)
	}
	for i := range want {
		if found[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, found[i], want[i])
		}
	}

	// the export's own cluster, or a cluster with all of it, has nothing to collide with
	if found, _ := (DryRunVerifier{}).collisions(objs, live, diffs); found != nil {
		t.Errorf("the export's own cluster must list nothing: %+v", found)
	}
	all := append([]*unstructured.Unstructured{}, live...)
	all[6] = objs[6].DeepCopy()
	if found, none := (DryRunVerifier{OtherCluster: true}).collisions(objs, all, make([]*Diff, len(objs))); found != nil || none {
		t.Errorf("a cluster with all of the export is restored, nothing collides: %+v %v", found, none)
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
