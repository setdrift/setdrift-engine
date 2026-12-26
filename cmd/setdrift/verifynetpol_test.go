// tests verify's network policy check, the engines themselves are tested in pkg/netpolicy

package main

import (
	"cmp"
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
		got := checkPolicyKind(cnp, 2, c.source, c.target, "no access", "", c.accepted, kindVersions{})
		if got.Failed != c.fail || got.Warning != c.warn || !strings.Contains(got.Message, c.says) || got.Kind != cnp.Key() {
			t.Errorf("%s: %+v", c.name, got)
		}
		// checking if the case fails, if so the message must name the decision that accepts it
		if c.fail && !strings.Contains(got.Message, "network-policy-enforcement/CiliumNetworkPolicy.cilium.io") {
			t.Errorf("%s: a failure must name the decision that accepts it: %s", c.name, got.Message)
		}
	}
}

// check that SIG Network's ClusterNetworkPolicy passes on each engine that enforces it and fails on Antrea with its gate left off, the default
func TestCheckClusterNetworkPolicy(t *testing.T) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	cnp := m.PolicyKind("policy.networking.k8s.io", "ClusterNetworkPolicy")
	// the versions each engine runs at, each one that enforces it
	tv := engineVersions{versions: map[string]string{"Calico": "v3.32.0", "Cilium": "v1.20.0", "GKE Dataplane V2": "v1.36.0-gke.4447000", "Antrea": "v2.8.0"},
		settings: map[string]map[string]string{"Cilium": {"enable-k8s-cluster-network-policy": "true"}, "Antrea": {}}}
	// each case is the target's engine and whether the check fails there
	for target, fail := range map[string]bool{"Calico": false, "Cilium": false, "GKE Dataplane V2": false, "Antrea": true, "Azure Network Policy Manager": true} {
		// invoking checkPolicyKind with a Calico source, its defined in verifynetpol.go
		got := checkPolicyKind(cnp, 1, "Calico", target, "no access", "", "", kindVersions{target: tv})
		if got.Failed != fail {
			t.Errorf("%s: failed %v, want %v: %s", target, got.Failed, fail, got.Message)
		}
	}
}

// check that a kind enforced only by some versions fails on a version outside them, warns loudly on one verify can't read, and fails then with the strict flag
func TestCheckPolicyKindVersions(t *testing.T) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	anp := m.PolicyKind("policy.networking.k8s.io", "AdminNetworkPolicy")
	// at builds this cluster's versions with Calico at v, read from its image
	at := func(v string) engineVersions {
		return engineVersions{versions: map[string]string{"Calico": v}, images: map[string]string{"Calico": "quay.io/calico/node:" + cmp.Or(v, "latest")}}
	}
	source := anp.EnforcedAt("Calico", capability.EngineFacts{Versions: map[string]string{"Calico": "v3.31.4"}})
	cases := []struct {
		name     string
		kv       kindVersions
		accepted string
		fail     bool
		warn     bool
		says     string
	}{
		{name: "in range", kv: kindVersions{source: source, target: at("v3.31.4")}, says: "3 AdminNetworkPolicy.policy.networking.k8s.io objects enforced here by Calico v3.31.4."},
		{name: "upgraded to 3.32", kv: kindVersions{source: source, target: at("v3.32.1")}, fail: true,
			says: "The source enforced its 3 AdminNetworkPolicy.policy.networking.k8s.io objects with Calico v3.31.4, and this cluster runs Calico v3.32.1, which stopped enforcing AdminNetworkPolicy in v3.32.0"},
		{name: "upgraded and accepted", kv: kindVersions{source: source, target: at("v3.32.1")}, accepted: "--accept-unenforced-network-policies", warn: true, says: "Accepted unenforced"},
		{name: "unknown version", kv: kindVersions{source: source, target: at("")}, warn: true,
			says: "Verify can't read Calico's version here (from quay.io/calico/node:latest), and only Calico 3.29.0 or later and before 3.32.0 enforces"},
		{name: "unknown version, strict", kv: kindVersions{source: source, target: at(""), strict: true}, fail: true, says: "It fails because --strict-network-policy-versions was given."},
		{name: "unknown version, accepted", kv: kindVersions{source: source, target: at(""), strict: true}, accepted: "accept-unenforced in translate-decisions.yaml", warn: true, says: "Accepted unenforced"},
		// an export from an earlier version records no versions, so the source reads as version unknown and this cluster is still checked
		{name: "older export", kv: kindVersions{source: anp.EnforcedAt("Calico", capability.EngineFacts{}), target: at("v3.32.1")}, fail: true, says: "with Calico, and this cluster runs Calico v3.32.1"},
	}
	for _, c := range cases {
		// invoking checkPolicyKind on each case, its defined in verifynetpol.go
		got := checkPolicyKind(anp, 3, "Calico", "Calico", "", "", c.accepted, c.kv)
		if got.Failed != c.fail || got.Warning != c.warn || !strings.Contains(got.Message, c.says) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
	// the report carries both versions
	if got := checkPolicyKind(anp, 3, "Calico", "Calico", "", "", "", kindVersions{source: source, target: at("v3.32.1")}); got.SourceVersion != "v3.31.4" || got.TargetVersion != "v3.32.1" {
		t.Errorf("versions %q %q", got.SourceVersion, got.TargetVersion)
	}
}

// check that ClusterNetworkPolicy on Cilium fails with its switch off, warns when cilium-config can't be read, and fails then with the strict flag
func TestCheckCiliumSwitch(t *testing.T) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	cnp := m.PolicyKind("policy.networking.k8s.io", "ClusterNetworkPolicy")
	off := engineVersions{versions: map[string]string{"Cilium": "v1.20.0"}, settings: map[string]map[string]string{"Cilium": {}}}
	got := checkPolicyKind(cnp, 1, "Calico", "Cilium", "", "", "", kindVersions{target: off})
	if !got.Failed || !strings.Contains(got.Message, "this cluster runs Cilium v1.20.0 with enable-k8s-cluster-network-policy turned off in kube-system/cilium-config") {
		t.Errorf("off: %+v", got)
	}
	unread := engineVersions{versions: map[string]string{"Cilium": "v1.20.0"}, settingsWhy: map[string]string{"Cilium": "these credentials can't read the ConfigMap kube-system/cilium-config"}}
	got = checkPolicyKind(cnp, 1, "Calico", "Cilium", "", "", "", kindVersions{target: unread})
	if got.Failed || !got.Warning || !strings.Contains(got.Message, "Verify can't tell if Cilium has enable-k8s-cluster-network-policy turned on here (these credentials can't read") {
		t.Errorf("unread: %+v", got)
	}
	if got := checkPolicyKind(cnp, 1, "Calico", "Cilium", "", "", "", kindVersions{target: unread, strict: true}); !got.Failed {
		t.Errorf("unread, strict: %+v", got)
	}
}

// check that AdminNetworkPolicy on Antrea passes with the controller's gate on, fails with it left off, and warns, saying why, when the gate is left to AllAlpha or antrea-config kept only its keys
func TestCheckAntreaGates(t *testing.T) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	anp := m.PolicyKind("policy.networking.k8s.io", "AdminNetworkPolicy")
	gate := netpolicy.AntreaGate + "AdminNetworkPolicy"
	// with builds this cluster's facts with Antrea v2.6.0 and its gates, nil for an antrea-config that couldnt be read
	with := func(gates map[string]string) kindVersions {
		ev := engineVersions{versions: map[string]string{"Antrea": "v2.6.0"}, settings: map[string]map[string]string{}}
		if gates != nil {
			ev.settings["Antrea"] = gates
		}
		return kindVersions{target: ev}
	}
	cases := []struct {
		name       string
		kv         kindVersions
		fail, warn bool
		says       string
	}{
		{"on", with(map[string]string{gate: "true"}), false, false, "1 AdminNetworkPolicy.policy.networking.k8s.io object enforced here by Antrea v2.6.0."},
		{"left off", with(map[string]string{}), true, false, "this cluster runs Antrea v2.6.0 with featureGates.AdminNetworkPolicy turned off in kube-system/antrea-config"},
		{"AllAlpha", with(map[string]string{gate: netpolicy.AntreaAllAlpha}), false, true, "(the ConfigMap kube-system/antrea-config doesn't set featureGates.AdminNetworkPolicy and turns AllAlpha on)"},
		{"keys only", with(nil), false, true, "(the ConfigMap kube-system/antrea-config doesn't hold values verify can read)"},
	}
	for _, c := range cases {
		// invoking checkPolicyKind with a Calico source, its defined in verifynetpol.go
		got := checkPolicyKind(anp, 1, "Calico", "Antrea", "", "", "", c.kv)
		if got.Failed != c.fail || got.Warning != c.warn || !strings.Contains(got.Message, c.says) {
			t.Errorf("%s: %+v", c.name, got)
		}
	}
}

// check that this cluster's Antrea gates are read from antrea-config's controller file, with the version from the agent's image
func TestTargetAntreaSettings(t *testing.T) {
	ds := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "kube-system", "name": "antrea-agent"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": "antrea-agent", "image": "antrea/antrea-agent-ubuntu:v2.7.0"}}}}}}}
	cfg := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"namespace": "kube-system", "name": "antrea-config"},
		"data":     map[string]any{"antrea-controller.conf": "featureGates:\n  ClusterNetworkPolicy: true\n"}}}
	lists := map[schema.GroupVersionResource]string{daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds, cfg)
	e, _, _, ev := targetNetworkPolicy(context.Background(), dyn, "")
	if e != "Antrea" || ev.versions["Antrea"] != "v2.7.0" || ev.settings["Antrea"][netpolicy.AntreaGate+"ClusterNetworkPolicy"] != "true" {
		t.Errorf("%q %v %v", e, ev.versions, ev.settings)
	}
}

// check that OpenShift's switch is read from ovnkube-config in openshift-ovn-kubernetes and passes AdminNetworkPolicy, and a refused get warns naming the ConfigMap
func TestTargetOVNSettings(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	anp := m.PolicyKind("policy.networking.k8s.io", "AdminNetworkPolicy")
	ds := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "openshift-ovn-kubernetes", "name": "ovnkube-node"}}}
	cfg := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"namespace": "openshift-ovn-kubernetes", "name": "ovnkube-config"},
		"data":     map[string]any{"ovnkube.conf": "[ovnkubernetesfeature]\nenable-admin-network-policy=true\n"}}}
	lists := map[schema.GroupVersionResource]string{daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	e, _, _, ev := targetNetworkPolicy(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds, cfg), "")
	if got := checkPolicyKind(anp, 2, "Calico", e, "", "", "", kindVersions{target: ev}); got.Failed || got.Warning || got.Message != "2 AdminNetworkPolicy.policy.networking.k8s.io objects enforced here by OVN-Kubernetes." {
		t.Errorf("on: %+v", got)
	}
	locked := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds)
	locked.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "ovnkube-config", nil)
	})
	e, _, _, ev = targetNetworkPolicy(context.Background(), locked, "")
	if got := checkPolicyKind(anp, 2, "Calico", e, "", "", "", kindVersions{target: ev}); got.Failed || !got.Warning || !strings.Contains(got.Message, "can't read the ConfigMap openshift-ovn-kubernetes/ovnkube-config (verify needs get on it") {
		t.Errorf("forbidden: %+v", got)
	}
	// upstream's ovnkube-node without the switch fails, with no ConfigMap read
	up := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "ovn-kubernetes", "name": "ovnkube-node"}}}
	e, _, _, ev = targetNetworkPolicy(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, up), "")
	if got := checkPolicyKind(anp, 2, "Calico", e, "", "", "", kindVersions{target: ev}); !got.Failed || !strings.Contains(got.Message, "this cluster runs OVN-Kubernetes with enable-admin-network-policy turned off") {
		t.Errorf("upstream off: %+v", got)
	}
}

// check that this cluster's Cilium settings are read from cilium-config, and a refused get leaves them unknown, naming the permission
func TestTargetCiliumSettings(t *testing.T) {
	ds := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "kube-system", "name": "cilium"}}}
	cfg := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"namespace": "kube-system", "name": "cilium-config"}, "data": map[string]any{"enable-k8s-cluster-network-policy": "true"}}}
	lists := map[schema.GroupVersionResource]string{daemonSetsGVR: "DaemonSetList", configMapsGVR: "ConfigMapList"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds, cfg)
	if e, _, _, ev := targetNetworkPolicy(context.Background(), dyn, ""); e != "Cilium" || ev.settings["Cilium"]["enable-k8s-cluster-network-policy"] != "true" {
		t.Errorf("%q %v", e, ev.settings)
	}
	locked := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ds)
	locked.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, "cilium-config", nil)
	})
	if _, _, _, ev := targetNetworkPolicy(context.Background(), locked, ""); ev.settings["Cilium"] != nil || !strings.Contains(ev.settingsWhy["Cilium"], "verify needs get on it") {
		t.Errorf("forbidden: %v %v", ev.settings, ev.settingsWhy)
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
	if e, why, _, ev := targetNetworkPolicy(context.Background(), dyn, "v1.36.0-gke.4447000"); e != "GKE Dataplane V2" || why != "" || ev.versions["GKE Dataplane V2"] != "v1.36.0-gke.4447000" {
		t.Errorf("%q %q %v", e, why, ev.versions)
	}
	// a cluster without DaemonSets runs no engine
	empty := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	if e, _, _, _ := targetNetworkPolicy(context.Background(), empty, ""); e != netpolicy.None {
		t.Errorf("no engine: %q", e)
	}
	// a cluster that refuses to list DaemonSets leaves the engine unknown, with the missing permission named
	locked := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists)
	locked.PrependReactor("list", "daemonsets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "daemonsets"}, "", nil)
	})
	if e, why, _, _ := targetNetworkPolicy(context.Background(), locked, ""); e != netpolicy.Unknown || !strings.Contains(why, "list on daemonsets.apps") {
		t.Errorf("forbidden: %q %q", e, why)
	}
	// OpenShift's ovnkube-node is found in openshift-ovn-kubernetes
	ovn := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": "openshift-ovn-kubernetes", "name": "ovnkube-node"}}}
	if e, why, _, _ := targetNetworkPolicy(context.Background(), dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, ovn), ""); e != netpolicy.OVNKubernetes || why != "" {
		t.Errorf("openshift: %q %q", e, why)
	}
	// refusedIn builds a cluster running ds that refuses to list DaemonSets in the OVN-Kubernetes namespaces, as a Role limited to kube-system does
	refusedIn := func(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
		c := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), lists, objs...)
		c.PrependReactor("list", "daemonsets", func(a k8stesting.Action) (bool, runtime.Object, error) {
			if netpolicy.Optional(a.GetNamespace()) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "apps", Resource: "daemonsets"}, "", nil)
			}
			return false, nil, nil
		})
		return c
	}
	// an engine found in kube-system doesnt need the OVN-Kubernetes namespaces
	if e, why, _, _ := targetNetworkPolicy(context.Background(), refusedIn(ds), "v1.36.0-gke.4447000"); e != "GKE Dataplane V2" || why != "" {
		t.Errorf("refused in ovn's namespaces, with anetd: %q %q", e, why)
	}
	// with none found, OVN-Kubernetes could be the engine, so its unknown, naming the namespaces
	if e, why, _, _ := targetNetworkPolicy(context.Background(), refusedIn(), ""); e != netpolicy.Unknown || !strings.Contains(why, "list DaemonSets in ovn-kubernetes or openshift-ovn-kubernetes") {
		t.Errorf("refused in ovn's namespaces, no engine: %q %q", e, why)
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
	e, why, idle, _ := targetNetworkPolicy(context.Background(), dyn, "")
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
