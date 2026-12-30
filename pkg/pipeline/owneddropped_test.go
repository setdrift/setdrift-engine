// tests that a capture records in its scope what the ownership stage left out by owner, per type, so a translation can tell an Ingress it left out from one that isn't there

package pipeline_test

import (
	"context"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// owned builds an object in shop with a uid, and a controller owner when owner is set
func owned(apiVersion, kind, name string, uid, owner types.UID) *resource.Object {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	u.SetNamespace("shop")
	u.SetName(name)
	u.SetUID(uid)
	if owner != "" {
		yes := true
		u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "acme.io/v1", Kind: "Solver", Name: "web", UID: owner, Controller: &yes}})
	}
	return resource.New(u)
}

// check that a cert-manager-like solver's Ingress, left out because its owner was read, is counted in the scope's ownedDropped, a kept one with an owner that wasn't read isn't, and the caller's scope doesn't change, review five H-1
func TestOwnedDroppedRecorded(t *testing.T) {
	scope := &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}
	res := &collect.Result{Scope: scope, Objects: []*resource.Object{
		owned("acme.io/v1", "Solver", "web", "u-solver", ""),
		owned("networking.k8s.io/v1", "Ingress", "solver-web", "u-ing", "u-solver"),
		owned("networking.k8s.io/v1", "Ingress", "web", "u-web", ""),
		owned("v1", "ConfigMap", "solver-a", "u-cm1", "u-solver"),
		owned("v1", "ConfigMap", "solver-b", "u-cm2", "u-solver"),
		// owned, but its owner wasn't read, so its kept and not counted
		owned("v1", "ConfigMap", "orphan", "u-cm3", "u-gone"),
	}}
	snap, err := pipeline.New(fixed{res}).Run(context.Background(), snapshot.Meta{})
	if err != nil {
		t.Fatal(err)
	}
	want := &snapshotv1alpha1.OwnedDropped{Types: []*snapshotv1alpha1.DroppedType{
		{Kind: "ConfigMap", Count: 2},
		{Group: "networking.k8s.io", Kind: "Ingress", Count: 1},
	}}
	if got := snap.GetScope().GetOwnedDropped(); !proto.Equal(got, want) {
		t.Errorf("ownedDropped %v, want %v", got, want)
	}
	if scope.OwnedDropped != nil {
		t.Errorf("the collector's scope changed: %v", scope)
	}
	// nothing left out by owner is recorded as set and empty, so a reader tells it from a snapshot from before
	res = &collect.Result{Scope: &snapshotv1alpha1.ReadScope{Mode: snapshot.ScopeCluster}, Objects: []*resource.Object{owned("networking.k8s.io/v1", "Ingress", "web", "u-web", "")}}
	if snap, err = pipeline.New(fixed{res}).Run(context.Background(), snapshot.Meta{}); err != nil {
		t.Fatal(err)
	}
	if got := snap.GetScope().GetOwnedDropped(); got == nil || len(got.GetTypes()) != 0 {
		t.Errorf("ownedDropped %v, want set and empty", got)
	}
	// set and empty stays set through the .pb and the .json
	b, err := proto.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var back snapshotv1alpha1.Snapshot
	if err := proto.Unmarshal(b, &back); err != nil || back.GetScope().GetOwnedDropped() == nil {
		t.Errorf("unset after the .pb: %v", err)
	}
	j, err := protojson.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	back = snapshotv1alpha1.Snapshot{}
	if err := protojson.Unmarshal(j, &back); err != nil || back.GetScope().GetOwnedDropped() == nil {
		t.Errorf("unset after the .json %s: %v", j, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
