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
		{"policy.networking.k8s.io", "AdminNetworkPolicy", "Antrea", true},
		{"policy.networking.k8s.io", "BaselineAdminNetworkPolicy", "GKE Dataplane V2", false},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Calico", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Cilium", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "GKE Dataplane V2", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Antrea", true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", "Azure Network Policy Manager", false},
		// OVN-Kubernetes enforces NetworkPolicy and the v1alpha1 kinds, those with its switch on, and not ClusterNetworkPolicy
		{"networking.k8s.io", "NetworkPolicy", netpolicy.OVNKubernetes, true},
		{"policy.networking.k8s.io", "AdminNetworkPolicy", netpolicy.OVNKubernetes, true},
		{"policy.networking.k8s.io", "BaselineAdminNetworkPolicy", netpolicy.OVNKubernetes, true},
		{"policy.networking.k8s.io", "ClusterNetworkPolicy", netpolicy.OVNKubernetes, false},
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
		// Cilium's ClusterNetworkPolicy switch is on in every case, TestPolicySetting covers it
		got := k.EnforcedAt(c.detected, EngineFacts{Versions: c.versions, Settings: map[string]map[string]string{"Cilium": {cnpSwitch: "true"}}})
		if got.State != c.want || got.Reason != c.reason {
			t.Errorf("%s on %q at %v: got %v %q, want %v %q", c.kind, c.detected, c.versions, got.State, got.Reason, c.want, c.reason)
		}
	}
}

// cnpSwitch is Cilium's setting that turns ClusterNetworkPolicy on
const cnpSwitch = "enable-k8s-cluster-network-policy"

// check that Cilium enforces ClusterNetworkPolicy only with its switch on, a missing key is off in 1.20 and unknown from 1.21, and an unread ConfigMap is unknown
func TestPolicySetting(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	k := m.PolicyKind("policy.networking.k8s.io", "ClusterNetworkPolicy")
	// each case is Cilium's version, its settings, nil when its ConfigMap wasnt read, and what EnforcedAt gives
	cases := []struct {
		name, version string
		settings      map[string]string
		want          EnforcementState
		reason        string
	}{
		{"on", "v1.20.0", map[string]string{cnpSwitch: "true"}, Enforced, ""},
		{"on in capitals", "v1.20.3", map[string]string{cnpSwitch: "True"}, Enforced, ""},
		{"off", "v1.20.0", map[string]string{cnpSwitch: "false"}, NotEnforced, "Cilium v1.20.0 with enable-k8s-cluster-network-policy turned off in kube-system/cilium-config, so it doesn't enforce ClusterNetworkPolicy"},
		{"missing on 1.20", "v1.20.6", map[string]string{}, NotEnforced, "Cilium v1.20.6 with enable-k8s-cluster-network-policy turned off in kube-system/cilium-config, so it doesn't enforce ClusterNetworkPolicy (it's off unless set)"},
		{"missing on 1.21", "v1.21.0", map[string]string{}, VersionUnknown, ""},
		{"off on 1.21", "v1.21.0", map[string]string{cnpSwitch: "false"}, NotEnforced, "Cilium v1.21.0 with enable-k8s-cluster-network-policy turned off in kube-system/cilium-config, so it doesn't enforce ClusterNetworkPolicy"},
		{"a value dropped", "v1.20.0", map[string]string{cnpSwitch: ""}, VersionUnknown, ""},
		{"configmap unread", "v1.20.0", nil, VersionUnknown, ""},
		// a version before the range is out of range whatever the switch says
		{"too old", "v1.19.4", map[string]string{cnpSwitch: "true"}, NotEnforced, "Cilium v1.19.4, which enforces ClusterNetworkPolicy only from v1.20.0"},
	}
	for _, c := range cases {
		facts := EngineFacts{Versions: map[string]string{"Cilium": c.version}, Settings: map[string]map[string]string{}}
		if c.settings != nil {
			facts.Settings["Cilium"] = c.settings
		}
		got := k.EnforcedAt("Cilium", facts)
		if got.State != c.want || got.Reason != c.reason || (c.want == VersionUnknown) != got.SettingUnknown {
			t.Errorf("%s: got %v %q unknown setting %v, want %v %q", c.name, got.State, got.Reason, got.SettingUnknown, c.want, c.reason)
		}
	}
}

// check that Antrea enforces each SIG Network kind only from its release with the controller's gate on, a missing gate is off before 2.9 and unknown from it, and AllAlpha or an unread ConfigMap is unknown
func TestPolicyAntreaGates(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const anpGate, cnpGate = netpolicy.AntreaGate + "AdminNetworkPolicy", netpolicy.AntreaGate + "ClusterNetworkPolicy"
	// each case is a kind, Antrea's version, its gates, nil when antrea-config wasnt read, and what EnforcedAt gives
	cases := []struct {
		kind, version string
		gates         map[string]string
		want          EnforcementState
		reason        string
	}{
		{"AdminNetworkPolicy", "v1.13.0", map[string]string{anpGate: "true"}, Enforced, ""},
		{"BaselineAdminNetworkPolicy", "v2.8.0", map[string]string{anpGate: "true"}, Enforced, ""},
		{"AdminNetworkPolicy", "v1.12.3", map[string]string{anpGate: "true"}, NotEnforced, "Antrea v1.12.3, which enforces AdminNetworkPolicy only from v1.13.0"},
		{"AdminNetworkPolicy", "v2.6.0", map[string]string{anpGate: "false"}, NotEnforced, "Antrea v2.6.0 with featureGates.AdminNetworkPolicy turned off in kube-system/antrea-config, so it doesn't enforce AdminNetworkPolicy"},
		{"AdminNetworkPolicy", "v2.8.0", map[string]string{}, NotEnforced, "Antrea v2.8.0 with featureGates.AdminNetworkPolicy turned off in kube-system/antrea-config, so it doesn't enforce AdminNetworkPolicy (it's off unless set)"},
		{"AdminNetworkPolicy", "v2.9.0", map[string]string{}, VersionUnknown, ""},
		{"AdminNetworkPolicy", "v2.6.0", map[string]string{anpGate: netpolicy.AntreaAllAlpha}, VersionUnknown, ""},
		{"AdminNetworkPolicy", "v2.6.0", nil, VersionUnknown, ""},
		// the ClusterNetworkPolicy gate doesnt turn the v1alpha1 kinds on
		{"AdminNetworkPolicy", "v2.7.0", map[string]string{cnpGate: "true"}, NotEnforced, "Antrea v2.7.0 with featureGates.AdminNetworkPolicy turned off in kube-system/antrea-config, so it doesn't enforce AdminNetworkPolicy (it's off unless set)"},
		{"ClusterNetworkPolicy", "v2.7.0", map[string]string{cnpGate: "true"}, Enforced, ""},
		{"ClusterNetworkPolicy", "v2.6.4", map[string]string{cnpGate: "true"}, NotEnforced, "Antrea v2.6.4, which enforces ClusterNetworkPolicy only from v2.7.0"},
		{"ClusterNetworkPolicy", "v2.8.0", map[string]string{anpGate: "true"}, NotEnforced, "Antrea v2.8.0 with featureGates.ClusterNetworkPolicy turned off in kube-system/antrea-config, so it doesn't enforce ClusterNetworkPolicy (it's off unless set)"},
		{"ClusterNetworkPolicy", "", map[string]string{cnpGate: "true"}, VersionUnknown, ""},
	}
	for _, c := range cases {
		facts := EngineFacts{Versions: map[string]string{"Antrea": c.version}, Settings: map[string]map[string]string{}}
		if c.gates != nil {
			facts.Settings["Antrea"] = c.gates
		}
		got := m.PolicyKind("policy.networking.k8s.io", c.kind).EnforcedAt("Antrea", facts)
		if got.State != c.want || got.Reason != c.reason {
			t.Errorf("%s on Antrea %s with %v: got %v %q, want %v %q", c.kind, c.version, c.gates, got.State, got.Reason, c.want, c.reason)
		}
	}
}

// check that OVN-Kubernetes enforces the v1alpha1 kinds with its switch on, at any version or none read, a missing switch is off, and an unread ConfigMap or a value from elsewhere is unknown
func TestPolicyOVNSwitch(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	const on = netpolicy.OVNANPSetting
	// each case is the kind, OVN-Kubernetes's version, its settings, nil when they werent read, and what EnforcedAt gives
	cases := []struct {
		kind, version string
		settings      map[string]string
		want          EnforcementState
		reason        string
	}{
		{"AdminNetworkPolicy", "", map[string]string{on: "true"}, Enforced, ""},
		{"BaselineAdminNetworkPolicy", "v1.4.0", map[string]string{on: "true"}, Enforced, ""},
		{"AdminNetworkPolicy", "", map[string]string{on: "false"}, NotEnforced, "OVN-Kubernetes with enable-admin-network-policy turned off in ovnkube-node's flags or openshift-ovn-kubernetes/ovnkube-config, so it doesn't enforce AdminNetworkPolicy"},
		{"AdminNetworkPolicy", "", map[string]string{}, NotEnforced, "OVN-Kubernetes with enable-admin-network-policy turned off in ovnkube-node's flags or openshift-ovn-kubernetes/ovnkube-config, so it doesn't enforce AdminNetworkPolicy (it's off unless set)"},
		{"AdminNetworkPolicy", "", nil, VersionUnknown, ""},
		{"AdminNetworkPolicy", "", map[string]string{on: netpolicy.OVNEnvFrom}, VersionUnknown, ""},
		{"ClusterNetworkPolicy", "", map[string]string{on: "true"}, NotEnforced, ""},
	}
	for _, c := range cases {
		facts := EngineFacts{Versions: map[string]string{}, Settings: map[string]map[string]string{}}
		if c.version != "" {
			facts.Versions[netpolicy.OVNKubernetes] = c.version
		}
		if c.settings != nil {
			facts.Settings[netpolicy.OVNKubernetes] = c.settings
		}
		got := m.PolicyKind("policy.networking.k8s.io", c.kind).EnforcedAt(netpolicy.OVNKubernetes, facts)
		if got.State != c.want || got.Reason != c.reason {
			t.Errorf("%s with %v: got %v %q, want %v %q", c.kind, c.settings, got.State, got.Reason, c.want, c.reason)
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
		"AdminNetworkPolicy":         "Calico 3.29.0 or later and before 3.32.0, Antrea 1.13.0 or later with featureGates.AdminNetworkPolicy turned on, or OVN-Kubernetes with enable-admin-network-policy turned on",
		"BaselineAdminNetworkPolicy": "Calico 3.30.0 or later and before 3.32.0, Antrea 1.13.0 or later with featureGates.AdminNetworkPolicy turned on, or OVN-Kubernetes with enable-admin-network-policy turned on",
		"ClusterNetworkPolicy":       "Calico 3.32.0 or later, Cilium 1.20.0 or later with enable-k8s-cluster-network-policy turned on, GKE Dataplane V2 on GKE 1.36.0-gke.4447000 or later, or Antrea 2.7.0 or later with featureGates.ClusterNetworkPolicy turned on",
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
