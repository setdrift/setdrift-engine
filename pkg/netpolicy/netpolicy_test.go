// tests engine detection, the engines Detect names and how a result splits into them

package netpolicy

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ds builds a DaemonSet in ns named name, with one container and its args
func ds(ns, name, container string, args ...any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "DaemonSet",
		"metadata": map[string]any{"namespace": ns, "name": name},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": container, "args": args},
		}}}},
	}}
}

// kindnet builds kind's kindnet DaemonSet running image, with its args
func kindnet(image string, args ...any) *unstructured.Unstructured {
	o := ds("kube-system", "kindnet", "kindnet-cni", args...)
	cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	cs[0].(map[string]any)["image"] = image
	_ = unstructured.SetNestedSlice(o.Object, cs, "spec", "template", "spec", "containers")
	return o
}

// withReady takes a DaemonSet and gives it the status of a live one, with n ready Pods
func withReady(o *unstructured.Unstructured, n int64) *unstructured.Unstructured {
	o.Object["status"] = map[string]any{"numberReady": n, "desiredNumberScheduled": n}
	return o
}

// check that each engine is recognized, and the ones that can run without enforcing arent counted then
func TestDetect(t *testing.T) {
	// cm builds the VPC CNI's ConfigMap with its policy controller switch set to v
	cm := func(v string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"namespace": "kube-system", "name": VPCCNIConfigMap},
			"data":     map[string]any{"enable-network-policy-controller": v}}}
	}
	// the cases, each with the objects a cluster has and what Detect should give
	cases := []struct {
		name string
		objs []*unstructured.Unstructured
		want string
	}{
		{"nothing", nil, None},
		{"kube-proxy only", []*unstructured.Unstructured{ds("kube-system", "kube-proxy", "kube-proxy")}, None},
		{"gke dataplane v2", []*unstructured.Unstructured{ds("kube-system", "anetd", "cilium-agent")}, "GKE Dataplane V2"},
		{"calico operator", []*unstructured.Unstructured{ds("calico-system", "calico-node", "calico-node")}, "Calico"},
		{"azure npm", []*unstructured.Unstructured{ds("kube-system", "azure-npm", "azure-npm")}, "Azure Network Policy Manager"},
		{"vpc cni agent off", []*unstructured.Unstructured{ds("kube-system", "aws-node", "aws-network-policy-agent", "--enable-network-policy=false")}, None},
		{"vpc cni agent on", []*unstructured.Unstructured{ds("kube-system", "aws-node", "aws-network-policy-agent", "--enable-network-policy=true")}, "the EKS VPC CNI's network policy agent"},
		{"auto mode switch on", []*unstructured.Unstructured{cm("true")}, "the EKS VPC CNI's network policy agent"},
		{"auto mode switch off", []*unstructured.Unstructured{cm("false")}, None},
		{"kube-router without its firewall", []*unstructured.Unstructured{ds("kube-system", "kube-router", "kube-router", "--run-firewall=false")}, None},
		{"kube-router", []*unstructured.Unstructured{ds("kube-system", "kube-router", "kube-router", "--run-router=true")}, "kube-router"},
		// kind's kindnetd enforces from v20240813, kind v0.24.0, the standalone kindnet unless its policies are switched off
		{"kindnet", []*unstructured.Unstructured{kindnet("docker.io/kindest/kindnetd:v20240813-c6f155d6")}, "kindnet"},
		{"kindnet standalone", []*unstructured.Unstructured{kindnet("ghcr.io/aojea/kindnetd:v1.8.0")}, "kindnet"},
		{"kindnet before policies", []*unstructured.Unstructured{kindnet("docker.io/kindest/kindnetd:v20240513-cd2ac642")}, None},
		{"kindnet policies off", []*unstructured.Unstructured{kindnet("ghcr.io/aojea/kindnetd:v1.8.0", "--network-policy=false")}, None},
		// an engine's name in an app's namespace isnt the cluster's
		{"other namespace", []*unstructured.Unstructured{ds("shop", "cilium", "cilium")}, None},
		// a live DaemonSet with no ready Pods doesnt enforce yet, like GKE's calico-node before its nodes are recreated
		{"calico not ready", []*unstructured.Unstructured{withReady(ds("kube-system", "calico-node", "calico-node"), 0)}, None},
		{"calico ready", []*unstructured.Unstructured{withReady(ds("kube-system", "calico-node", "calico-node"), 1)}, "Calico"},
		{"two engines", []*unstructured.Unstructured{ds("kube-system", "cilium", "cilium"), ds("calico-system", "calico-node", "calico-node")}, "Calico, Cilium"},
	}
	// going over each case
	for _, c := range cases {
		// checking if Detect gives the expected engines
		if got := Detect(c.objs); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	// checking that only a result naming an engine counts as enforced
	if Enforced(None) || Enforced(Unknown) || !Enforced("Calico") {
		t.Error("Enforced")
	}
}

// check that a Detect result splits into its engines, none for None or Unknown, so a cluster running two counts for both
func TestEngines(t *testing.T) {
	// the results and the engines each should split into
	cases := map[string][]string{
		None:                nil,
		Unknown:             nil,
		"Cilium":            {"Cilium"},
		"Calico, " + VPCCNI: {"Calico", VPCCNI},
	}
	// going over each result
	for in, want := range cases {
		// checking if Engines splits it as expected
		if got := Engines(in); !slices.Equal(got, want) {
			t.Errorf("Engines(%q) = %q, want %q", in, got, want)
		}
	}
	// checking that every engine name splits back to itself, a name with ", " in it would break Engines
	for _, e := range Names() {
		// checking if the name splits into exactly one engine
		if got := Engines(e); len(got) != 1 {
			t.Errorf("engine %q splits into %q", e, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
