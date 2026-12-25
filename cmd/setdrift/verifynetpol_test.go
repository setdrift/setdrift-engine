// tests verify's network policy check, the engines themselves are tested in pkg/netpolicy

package main

import (
	"context"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/netpolicy"
)

// check that the NetworkPolicy check passes, warns or fails by what the source and this cluster enforce
func TestCheckNetworkPolicies(t *testing.T) {
	cases := []struct {
		name                     string
		policies                 int
		source, target, accepted string
		fail, warn, none         bool
		says                     string
	}{
		{name: "no policies", policies: 0, source: "Calico", target: netpolicy.None, none: true},
		{name: "source didn't enforce", policies: 3, source: netpolicy.None, target: netpolicy.None, none: true},
		{name: "both enforce", policies: 3, source: "Calico", target: "Cilium", says: "3 NetworkPolicies enforced here by Cilium"},
		{name: "lost enforcement", policies: 3, source: "GKE Dataplane V2", target: netpolicy.None, fail: true, says: "turn on the VPC CNI's network policy agent"},
		{name: "can't tell", policies: 1, source: "Calico", target: netpolicy.Unknown, fail: true, says: "verify can't tell if this cluster enforces them: no access"},
		{name: "accepted", policies: 3, source: "Calico", target: netpolicy.None, accepted: "--accept-unenforced-network-policies", warn: true, says: "Accepted unenforced (--accept-unenforced-network-policies)"},
		{name: "older export", policies: 2, source: netpolicy.Unknown, target: netpolicy.None, warn: true, says: "export again with this version"},
	}
	for _, c := range cases {
		// invoking checkNetworkPolicies on each case, its defined in verifynetpol.go
		got := checkNetworkPolicies(c.policies, c.source, c.target, "no access", "", c.accepted, "eks")
		// checking if the case expects no result, if so the check must give back nil
		if c.none {
			if got != nil {
				t.Errorf("%s: %+v", c.name, got)
			}
			continue
		}
		if got == nil || got.Failed != c.fail || got.Warning != c.warn || !strings.Contains(got.Message, c.says) {
			t.Errorf("%s: %+v", c.name, got)
		}
		// checking if the case fails, if so the message must name the flag that accepts it
		if c.fail && !strings.Contains(got.Message, "--accept-unenforced-network-policies") {
			t.Errorf("%s: a failure must say how to accept it on purpose: %s", c.name, got.Message)
		}
	}
}

// check that another policy kind passes only where one of its own engines runs, and fails loudly otherwise
func TestCheckPolicyKind(t *testing.T) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	cnp := m.PolicyKind("cilium.io", "CiliumNetworkPolicy")
	cases := []struct {
		name                     string
		source, target, accepted string
		fail, warn               bool
		says                     string
	}{
		{name: "both run cilium", source: "Cilium", target: "Cilium", says: "2 CiliumNetworkPolicy.cilium.io objects enforced here by Cilium"},
		{name: "calico isn't cilium", source: "Cilium", target: "Calico", fail: true, says: "this cluster runs Calico, which doesn't enforce them"},
		{name: "no engine", source: "Cilium", target: netpolicy.None, fail: true, says: "runs no network policy engine"},
		{name: "can't tell", source: "Cilium", target: netpolicy.Unknown, fail: true, says: "verify can't tell which engine this cluster runs: no access"},
		{name: "accepted", source: "Cilium", target: "Calico", accepted: "accept-unenforced in translate-decisions.yaml", warn: true, says: "Accepted unenforced"},
		{name: "older export", source: netpolicy.Unknown, target: "Calico", warn: true, says: "export again with this version"},
	}
	for _, c := range cases {
		// invoking checkPolicyKind on each case, its defined in verifynetpol.go
		got := checkPolicyKind(cnp, 2, c.source, c.target, "no access", "", c.accepted)
		if got.Failed != c.fail || got.Warning != c.warn || !strings.Contains(got.Message, c.says) || got.Kind != cnp.Key() {
			t.Errorf("%s: %+v", c.name, got)
		}
		// checking if the case fails, if so the message must name the decision that accepts it
		if c.fail && !strings.Contains(got.Message, "network-policy-enforcement/CiliumNetworkPolicy.cilium.io") {
			t.Errorf("%s: a failure must name the decision that accepts it: %s", c.name, got.Message)
		}
	}
}

// check that SIG Network's ClusterNetworkPolicy passes on each engine that enforces it and fails on Antrea, whose support is off by default
func TestCheckClusterNetworkPolicy(t *testing.T) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	cnp := m.PolicyKind("policy.networking.k8s.io", "ClusterNetworkPolicy")
	// each case is the target's engine and whether the check fails there
	for target, fail := range map[string]bool{"Calico": false, "Cilium": false, "GKE Dataplane V2": false, "Antrea": true, "Azure Network Policy Manager": true} {
		// invoking checkPolicyKind with a Calico source, its defined in verifynetpol.go
		got := checkPolicyKind(cnp, 1, "Calico", target, "no access", "", "")
		if got.Failed != fail {
			t.Errorf("%s: failed %v, want %v: %s", target, got.Failed, fail, got.Message)
		}
	}
}

// check that the kinds are counted apart, NetworkPolicy left to its own check, and a kind the table doesnt know counted to warn about
func TestCountPolicyKinds(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	// obj takes an apiVersion, a kind and a namespace and builds an object named p
	obj := func(apiVersion, kind, ns string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": map[string]any{"name": "p", "namespace": ns}}}
	}
	objs := []*unstructured.Unstructured{
		obj("networking.k8s.io/v1", "NetworkPolicy", "shop"),
		obj("cilium.io/v2", "CiliumNetworkPolicy", "shop"),
		obj("cilium.io/v2", "CiliumNetworkPolicy", "billing"),
		obj("cilium.io/v2", "CiliumClusterwideNetworkPolicy", ""),
		obj("crd.antrea.io/v1beta1", "ClusterNetworkPolicy", ""),
		obj("apps/v1", "Deployment", "shop"),
	}
	// invoking countPolicyKinds limited to shop, its defined in verifynetpol.go
	// the cluster-scoped kinds still count, billing is left out
	kinds, unknown := countPolicyKinds(m, objs, []string{"shop"})
	if len(kinds) != 2 || kinds[0].row.Key() != "CiliumClusterwideNetworkPolicy.cilium.io" || kinds[1].n != 1 || len(unknown) != 1 || unknown[0].key != "ClusterNetworkPolicy.crd.antrea.io" {
		t.Errorf("%+v %+v", kinds, unknown)
	}
}

// check that this cluster's engine is read from its DaemonSets, and a credential that can't list them leaves it unknown, saying what's missing
func TestTargetNetworkPolicy(t *testing.T) {
	ds := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "kube-system", "name": "anetd"}}}
	lists := map[schema.GroupVersionResource]string{daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds)
	// invoking targetNetworkPolicy on a cluster running anetd, GKE Dataplane V2's DaemonSet, its defined in verifynetpol.go
	if e, why, _ := targetNetworkPolicy(context.Background(), dyn); e != "GKE Dataplane V2" || why != "" {
		t.Errorf("%q %q", e, why)
	}
	// a cluster without DaemonSets runs no engine
	empty := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	if e, _, _ := targetNetworkPolicy(context.Background(), empty); e != netpolicy.None {
		t.Errorf("no engine: %q", e)
	}
	// a cluster that refuses to list DaemonSets leaves the engine unknown, with the missing permission named
	locked := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	locked.PrependReactor("list", "daemonsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "daemonsets"}, "", nil)
	})
	if e, why, _ := targetNetworkPolicy(context.Background(), locked); e != netpolicy.Unknown || !strings.Contains(why, "list on daemonsets.apps") {
		t.Errorf("forbidden: %q %q", e, why)
	}
}

// check that GKE's calico-node with no ready Pods, as before its nodes are recreated, reads as installed but not enforcing, and the message says so
func TestIdleEngine(t *testing.T) {
	ds := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "kube-system", "name": "calico-node"},
		"status":   map[string]any{"numberReady": int64(0), "desiredNumberScheduled": int64(0)}}}
	lists := map[schema.GroupVersionResource]string{daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds)
	// invoking targetNetworkPolicy, it must report Calico as idle and no engine enforcing, its defined in verifynetpol.go
	e, why, idle := targetNetworkPolicy(context.Background(), dyn)
	if e != netpolicy.None || why != "" || idle != "Calico" {
		t.Fatalf("%q %q %q", e, why, idle)
	}
	// invoking checkNetworkPolicies, the failure must say Calico runs on no nodes and how to fix it on GKE
	c := checkNetworkPolicies(12, "Calico", e, why, idle, "", "gke")
	if !c.Failed || !strings.Contains(c.Message, "Calico is installed but runs on no nodes") || !strings.Contains(c.Message, "--node-pool") {
		t.Errorf("%+v", c)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
