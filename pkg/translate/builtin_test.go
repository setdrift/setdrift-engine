// tests that translate leaves out a class named like one the target platform comes with, and asks when the class isn't that built-in's stock storage

package translate

import (
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// builtinCase takes a StorageClass's parameters and earlier decisions, translates an EKS StorageClass named premium-rwo with a claim of it to GKE, and gives back the class's patch and the builtin-class decision, nil when theres none
func builtinCase(t *testing.T, params string, earlier []Decision) (*Patch, *Decision) {
	t.Helper()
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: premium-rwo}\nprovisioner: ebs.csi.eks.amazonaws.com\nparameters: "+params),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: premium-rwo, accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"),
	}
	r, err := Translate(objs, platform.EKS, platform.GKE, load(t), earlier, Source{})
	if err != nil {
		t.Fatal(err)
	}
	var d *Decision
	for i := range r.Decisions {
		if r.Decisions[i].Feature == "builtin-class/premium-rwo" {
			d = &r.Decisions[i]
		}
	}
	return patchFor(r, "StorageClass", "premium-rwo"), d
}

// check that a class with the built-in's kind of storage and its stock parameters is left out, so the target's own class serves its claims
func TestBuiltinClassStock(t *testing.T) {
	p, d := builtinCase(t, "{type: io2, iops: \"3000\"}", nil)
	if p == nil || !p.Delete || d != nil {
		t.Errorf("stock premium SSD named premium-rwo: patch %+v, decision %+v", p, d)
	}
}

// check that a class named like the built-in with settings of its own, or another kind of storage, is asked about with no default and isn't written over the target's class or dropped until its chosen
func TestBuiltinClassAsks(t *testing.T) {
	for name, params := range map[string]string{
		"its own IOPS":            "{type: io2, iops: \"16000\"}",
		"another kind of storage": "{type: gp3}",
		"a parameter of its own":  "{type: io2, iops: \"3000\", encrypted: \"true\"}",
	} {
		p, d := builtinCase(t, params, nil)
		if d == nil || d.Default != "" || d.Choose != "" {
			t.Errorf("%s: want a builtin-class decision with no default, got %+v", name, d)
			continue
		}
		if p != nil && p.Delete {
			t.Errorf("%s: left out before it was decided: %+v", name, p)
		}
		// checking if choosing leave-out leaves it out
		p, _ = builtinCase(t, params, []Decision{{Feature: "builtin-class/premium-rwo", Choose: LeaveOut, Basis: d.Basis}})
		if p == nil || !p.Delete {
			t.Errorf("%s: leave-out chosen, but the class wasn't left out: %+v", name, p)
		}
	}
}

// check that a class named like a built-in of another platform is written on a target that doesn't come with it, the way away from its home platform
func TestBuiltinClassAway(t *testing.T) {
	objs := []*unstructured.Unstructured{
		u(t, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: premium-rwo}\nprovisioner: pd.csi.storage.gke.io\nparameters: {type: pd-ssd}"),
		u(t, "apiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: data, namespace: shop}\nspec: {storageClassName: premium-rwo, accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}"),
	}
	r, err := Translate(objs, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "StorageClass", "premium-rwo")
	if p == nil || p.Delete || opAt(p, "/provisioner") == nil {
		t.Errorf("GKE's premium-rwo to EKS: want it written with EKS's provisioner, got %+v", p)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
