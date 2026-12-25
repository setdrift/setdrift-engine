// tests the network policy table, where each kind is enforced and which kinds read as unknown policies

package capability

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/netpolicy"
)

// check that each kind is enforced only where one of its engines runs, and a cluster running two engines counts for both
func TestPolicyEnforcedHere(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// each case is a kind, what netpolicy.Detect found, and whether the kind is enforced there
	cases := []struct {
		group, kind, detected string
		want                  bool
	}{
		{"networking.k8s.io", "NetworkPolicy", "Calico", true},
		{"networking.k8s.io", "NetworkPolicy", netpolicy.None, false},
		{"networking.k8s.io", "NetworkPolicy", netpolicy.Unknown, false},
		{"cilium.io", "CiliumNetworkPolicy", "Cilium", true},
		{"cilium.io", "CiliumNetworkPolicy", "Calico", false},
		{"cilium.io", "CiliumNetworkPolicy", "GKE Dataplane V2", false},
		{"cilium.io", "CiliumClusterwideNetworkPolicy", "GKE Dataplane V2", true},
		{"crd.projectcalico.org", "GlobalNetworkPolicy", "Calico, " + netpolicy.VPCCNI, true},
		{"networking.k8s.aws", "ApplicationNetworkPolicy", "Calico, " + netpolicy.VPCCNI, true},
		{"networking.k8s.aws", "ClusterNetworkPolicy", "Cilium", false},
		{"policy.networking.k8s.io", "AdminNetworkPolicy", "Cilium", false},
		{"policy.networking.k8s.io", "AdminNetworkPolicy", "Antrea", false},
		{"policy.networking.k8s.io", "BaselineAdminNetworkPolicy", "GKE Dataplane V2", false},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Calico", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Cilium", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "GKE Dataplane V2", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Antrea", false},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Azure Network Policy Manager", false},
	}
	for _, c := range cases {
		k := m.PolicyKind(c.group, c.kind)
		if k == nil {
			t.Fatalf("%s.%s: not in the table", c.kind, c.group)
		}
		if got := k.EnforcedHere(c.detected); got != c.want {
			t.Errorf("%s on %q: enforced %v, want %v", k.Key(), c.detected, got, c.want)
		}
	}
}

// check that a kind ending in NetworkPolicy that the table doesnt know is flagged, and any other kind isnt
func TestUnknownPolicy(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// each case is a kind and whether it reads as an unknown policy
	cases := []struct {
		group, kind string
		want        bool
	}{
		{"crd.antrea.io", "ClusterNetworkPolicy", true},
		{"cilium.io", "CiliumLocalRedirectPolicy", false},
		{"cilium.io", "CiliumNetworkPolicy", false},
		{"cilium.io", "CiliumEndpoint", false},
		{"kyverno.io", "ClusterPolicy", false},
	}
	for _, c := range cases {
		if got := m.UnknownPolicy(c.group, c.kind); got != c.want {
			t.Errorf("%s.%s: unknown %v, want %v", c.kind, c.group, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
