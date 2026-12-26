// tests that verify says a StorageClass wont work on a restore target before its applied, as well as after

package verify

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that an EKS StorageClass restored to kind, with no CSI driver, wont work, listed once with every reason, before the apply and after it
func TestUnservedClassBeforeApply(t *testing.T) {
	// invoking capability.Load for the map built into the binary, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	gp3 := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
		"metadata": map[string]any{"name": "gp3"}, "provisioner": "ebs.csi.aws.com", "parameters": map[string]any{"type": "gp3"}}}
	objs := []*unstructured.Unstructured{gp3}
	v := DryRunVerifier{Target: platform.Kind, Capability: m, Served: &Served{CSIDrivers: map[string]bool{}}}

	// before the apply the class isnt in the cluster
	missing := Diff{Ref: Ref(gp3), Kind: KindNotInCluster, Paths: []string{"not in the cluster: applying would create it"}}
	report := &Report{Total: 1, Diffs: []Diff{missing}}
	// invoking misfits to fold what the class names into the report, its defined in dryrun.go
	v.misfits(objs, []*unstructured.Unstructured{nil}, []*Diff{&missing}, report)
	if len(report.Diffs) != 1 || report.Diffs[0].Kind != KindWontWork {
		t.Fatalf("a class not in the cluster yet that won't work here must say so before the apply: %+v", report.Diffs)
	}
	paths := strings.Join(report.Diffs[0].Paths, "\n")
	for _, want := range []string{"applying would create it", "belongs to EKS", "(it runs none)"} {
		if !strings.Contains(paths, want) {
			t.Errorf("the reasons must say %q: %s", want, paths)
		}
	}

	// after the apply the live class carries the same provisioner, and claims still wait forever
	report = &Report{Total: 1, Clean: 1}
	v.misfits(objs, []*unstructured.Unstructured{gp3.DeepCopy()}, []*Diff{nil}, report)
	if len(report.AlreadyThere) != 0 || len(report.Diffs) != 1 || report.Diffs[0].Kind != KindWontWork {
		t.Fatalf("an applied class that won't work must be listed once, as won't work: already %+v, diffs %+v", report.AlreadyThere, report.Diffs)
	}
	if !slices.ContainsFunc(report.Diffs[0].Paths, func(p string) bool { return strings.Contains(p, "belongs to EKS") }) {
		t.Errorf("every reason must stay with the class: %+v", report.Diffs[0].Paths)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
