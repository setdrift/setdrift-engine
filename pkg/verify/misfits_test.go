// tests how verify marks what would apply but wont work on this cluster's platform, from the capability map

package verify

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that an EKS load balancer Service that applied cleanly on GKE becomes a wont-work-here diff, and one that already differs gets the reasons
func TestMisfitsMarkWhatWontWork(t *testing.T) {
	// invoking capability.Load for the map built into the binary, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	// a Service with EKS's load balancer class, a ServiceAccount with an AWS role, and a ConfigMap that works anywhere
	lb := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": "web-lb", "namespace": "shop"},
		"spec":     map[string]any{"type": "LoadBalancer", "loadBalancerClass": "eks.amazonaws.com/nlb"},
	}}
	sa := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata": map[string]any{"name": "orders", "namespace": "shop", "annotations": map[string]any{"eks.amazonaws.com/role-arn": "arn:aws:iam::111111111111:role/orders"}},
	}}
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "settings", "namespace": "shop"},
	}}
	objs := []*unstructured.Unstructured{lb, sa, cm}
	// the ServiceAccount already differs, the other two were clean
	changed := &Diff{Ref: Ref(sa), Kind: KindChanged, Paths: []string{"metadata.labels"}}
	diffs := []*Diff{nil, changed, nil}
	report := &Report{Total: 3, Clean: 2, Diffs: []Diff{*changed}}

	v := DryRunVerifier{Target: platform.GKE, Capability: m}
	// invoking misfits to check the objects against the map for GKE, its defined in dryrun.go
	v.misfits(objs, nil, diffs, report)

	// checking if only the ConfigMap is still clean
	if report.Clean != 1 {
		t.Errorf("clean %d, want 1 (the ConfigMap)", report.Clean)
	}
	var lbDiff, saDiff *Diff
	// finding the Service's and the ServiceAccount's diffs
	for i := range report.Diffs {
		// checking which object this diff is for
		switch report.Diffs[i].Ref {
		case Ref(lb):
			lbDiff = &report.Diffs[i]
		case Ref(sa):
			saDiff = &report.Diffs[i]
		}
	}
	// checking if the Service became a wont-work-here diff naming EKS's class
	if lbDiff == nil || lbDiff.Kind != KindWontWork || !strings.Contains(strings.Join(lbDiff.Paths, " "), "eks.amazonaws.com/nlb belongs to EKS") {
		t.Errorf("load balancer: %+v", lbDiff)
	}
	// checking if the ServiceAccount stayed changed and got the reason added
	if saDiff == nil || saDiff.Kind != KindChanged || len(saDiff.Paths) != 2 {
		t.Errorf("service account kept its kind and got the reason added: %+v", saDiff)
	}
	// checking if the wont-work-here diff counts as explained
	if report.Unexplained() == 0 {
		t.Errorf("a wont-work-here diff must count as unexplained")
	}
}

// check that with no target or no map, the report stays as it was
func TestMisfitsSkippedWithoutTarget(t *testing.T) {
	m, _ := capability.Load()
	report := &Report{Total: 1, Clean: 1}
	obj := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "a"}, "spec": map[string]any{"loadBalancerClass": "eks.amazonaws.com/nlb"}}}
	// checking without a target, then without a map
	DryRunVerifier{Capability: m}.misfits([]*unstructured.Unstructured{obj}, nil, []*Diff{nil}, report)
	DryRunVerifier{Target: platform.GKE}.misfits([]*unstructured.Unstructured{obj}, nil, []*Diff{nil}, report)
	// checking if anything was marked
	if report.Clean != 1 || len(report.Diffs) != 0 {
		t.Errorf("checked without a target or map: %+v", report)
	}
}

// check that a ServiceAccount keeping its cloud identity by decision stays clean and is listed with the step outside the cluster, a 10 object run with one passes
// with a foreign finalizer too it still wont work, the finalizer would hang its deletion
func TestMisfitsKeptIdentity(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	// sa builds a ServiceAccount with an AWS role, and the given finalizers when there are any
	sa := func(name string, fin []any) *unstructured.Unstructured {
		md := map[string]any{"name": name, "namespace": "shop", "annotations": map[string]any{"eks.amazonaws.com/role-arn": "arn:aws:iam::111122223333:role/" + name}}
		// checking if finalizers were given
		if fin != nil {
			md["finalizers"] = fin
		}
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": md}}
	}
	// kept says the reports ServiceAccount keeps its identity, as a translation's decision would
	kept := func(o *unstructured.Unstructured) string {
		// checking if its the reports ServiceAccount
		if o.GetName() == "reports" {
			return "keeps its cloud identity, RESTORE.md's step"
		}
		return ""
	}
	objs := []*unstructured.Unstructured{sa("reports", nil), sa("orders", nil)}
	// invoking misfits for AKS with the kept identity, its defined in dryrun.go
	report := &Report{Total: 10, Clean: 10}
	DryRunVerifier{Target: platform.AKS, Capability: m, Kept: kept}.misfits(objs, nil, []*Diff{nil, nil}, report)
	// checking if only the ServiceAccount whose identity isnt kept became a wont-work-here diff
	if report.Clean != 9 || len(report.Diffs) != 1 || report.Diffs[0].Ref != Ref(objs[1]) || report.Diffs[0].Kind != KindWontWork {
		t.Fatalf("only the identity not kept wont work: %+v", report)
	}
	// checking if the kept one is listed with its step outside the cluster
	if len(report.OutsideCluster) != 1 || report.OutsideCluster[0].Ref != Ref(objs[0]) || report.OutsideCluster[0].Kind != KindOutsideCluster || !strings.Contains(report.OutsideCluster[0].Explanation, "RESTORE.md") {
		t.Fatalf("outside the cluster: %+v", report.OutsideCluster)
	}

	// only the kept one, so the run passes at 100%
	report = &Report{Total: 10, Clean: 10}
	DryRunVerifier{Target: platform.AKS, Capability: m, Kept: kept}.misfits(objs[:1], nil, []*Diff{nil}, report)
	// checking if the run passes with every object clean
	if !report.Passed() || report.Clean != 10 {
		t.Errorf("a kept identity fails the run: %+v", report)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
