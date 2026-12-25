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

// check each ranged row's boundaries, a version just inside and just outside, an unknown version, and a version GKE builds
func TestPolicyEnforcedAt(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const anp, banp, cnp = "AdminNetworkPolicy", "BaselineAdminNetworkPolicy", "ClusterNetworkPolicy"
	// each case is a kind, what netpolicy.Detect found, the engines' versions, and what EnforcedAt gives
	cases := []struct {
		kind, detected string
		versions       map[string]string
		want           EnforcementState
		reason         string
	}{
		{anp, "Calico", map[string]string{"Calico": "v3.28.2"}, NotEnforced, "Calico v3.28.2, which enforces AdminNetworkPolicy only from v3.29.0"},
		{anp, "Calico", map[string]string{"Calico": "v3.29.0"}, Enforced, ""},
		{anp, "Calico", map[string]string{"Calico": "v3.31.9"}, Enforced, ""},
		{anp, "Calico", map[string]string{"Calico": "v3.32.0"}, NotEnforced, "Calico v3.32.0, which stopped enforcing AdminNetworkPolicy in v3.32.0"},
		{anp, "Calico", map[string]string{"Calico": "3.32.1"}, NotEnforced, "Calico v3.32.1, which stopped enforcing AdminNetworkPolicy in v3.32.0"},
		{anp, "Calico", map[string]string{"Calico": "v3.31.4-gke.2"}, Enforced, ""},
		{anp, "Calico", nil, VersionUnknown, ""},
		{anp, "Calico", map[string]string{"Calico": "latest"}, VersionUnknown, ""},
		{anp, "Cilium", map[string]string{"Cilium": "v1.20.0"}, NotEnforced, ""},
		{banp, "Calico", map[string]string{"Calico": "v3.29.5"}, NotEnforced, "Calico v3.29.5, which enforces BaselineAdminNetworkPolicy only from v3.30.0"},
		{banp, "Calico", map[string]string{"Calico": "v3.30.0"}, Enforced, ""},
		{cnp, "Calico", map[string]string{"Calico": "v3.31.9"}, NotEnforced, "Calico v3.31.9, which enforces ClusterNetworkPolicy only from v3.32.0"},
		{cnp, "Calico", map[string]string{"Calico": "v3.32.0"}, Enforced, ""},
		{cnp, "Calico", map[string]string{"Calico": "v3.32.0-gke.1"}, Enforced, ""},
		{cnp, "Cilium", map[string]string{"Cilium": "v1.19.4"}, NotEnforced, "Cilium v1.19.4, which enforces ClusterNetworkPolicy only from v1.20.0"},
		{cnp, "Cilium", map[string]string{"Cilium": "v1.20.0"}, Enforced, ""},
		{cnp, "GKE Dataplane V2", map[string]string{"GKE Dataplane V2": "v1.36.0-gke.4446999"}, NotEnforced, "GKE Dataplane V2 on GKE 1.36.0-gke.4446999, which enforces ClusterNetworkPolicy only from GKE 1.36.0-gke.4447000"},
		{cnp, "GKE Dataplane V2", map[string]string{"GKE Dataplane V2": "v1.36.0-gke.4447000"}, Enforced, ""},
		{cnp, "GKE Dataplane V2", map[string]string{"GKE Dataplane V2": "v1.37.0-gke.1"}, Enforced, ""},
		// two engines, an old Calico and a Cilium that enforces, the Cilium wins
		{cnp, "Calico, Cilium", map[string]string{"Calico": "v3.31.0", "Cilium": "v1.20.1"}, Enforced, ""},
		// two engines, an old Calico and a Cilium of unknown version, theres no telling
		{cnp, "Calico, Cilium", map[string]string{"Calico": "v3.31.0"}, VersionUnknown, ""},
		// a row without a range needs no version
		{"CiliumNetworkPolicy", "Cilium", nil, Enforced, ""},
	}
	for _, c := range cases {
		group := "policy.networking.k8s.io"
		if c.kind == "CiliumNetworkPolicy" {
			group = "cilium.io"
		}
		k := m.PolicyKind(group, c.kind)
		got := k.EnforcedAt(c.detected, c.versions)
		if got.State != c.want || got.Reason != c.reason {
			t.Errorf("%s on %q at %v: got %v %q, want %v %q", c.kind, c.detected, c.versions, got.State, got.Reason, c.want, c.reason)
		}
	}
}

// check that the engines are said with their versions when only some versions enforce the kind
func TestPolicyEngines(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	// each case is a kind and how its engines are said
	for kind, want := range map[string]string{
		"AdminNetworkPolicy":         "Calico 3.29.0 or later and before 3.32.0",
		"BaselineAdminNetworkPolicy": "Calico 3.30.0 or later and before 3.32.0",
		"ClusterNetworkPolicy":       "Calico 3.32.0 or later, Cilium 1.20.0 or later, or GKE Dataplane V2 on GKE 1.36.0-gke.4447000 or later",
	} {
		if got := m.PolicyKind("policy.networking.k8s.io", kind).Engines(); got != want {
			t.Errorf("%s: %q, want %q", kind, got, want)
		}
	}
	if got := m.PolicyKind("cilium.io", "CiliumClusterwideNetworkPolicy").Engines(); got != "Cilium or GKE Dataplane V2" {
		t.Errorf("CiliumClusterwideNetworkPolicy: %q", got)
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
