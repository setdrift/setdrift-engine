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

// withImage takes a DaemonSet and gives its container image
func withImage(o *unstructured.Unstructured, image string) *unstructured.Unstructured {
	cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
	cs[0].(map[string]any)["image"] = image
	_ = unstructured.SetNestedSlice(o.Object, cs, "spec", "template", "spec", "containers")
	return o
}

// check that each engine's version is read from its image tag, or the server's for GKE Dataplane V2, and an image that doesnt name an upstream release reads as unknown
func TestVersions(t *testing.T) {
	calico := func(image string) *unstructured.Unstructured {
		return withImage(ds("calico-system", "calico-node", "calico-node"), image)
	}
	// the cases, each with the objects a cluster has, the server's version, and the engine and version Versions should give
	cases := []struct {
		name         string
		objs         []*unstructured.Unstructured
		server       string
		engine, want string
	}{
		{"a v tag", []*unstructured.Unstructured{calico("quay.io/calico/node:v3.32.0")}, "", "Calico", "v3.32.0"},
		{"a bare tag", []*unstructured.Unstructured{calico("calico/node:3.32.0")}, "", "Calico", "3.32.0"},
		{"a tag with a digest", []*unstructured.Unstructured{calico("quay.io/calico/node:v3.31.4@sha256:0123")}, "", "Calico", "v3.31.4"},
		{"a digest only", []*unstructured.Unstructured{calico("quay.io/calico/node@sha256:0123")}, "", "Calico", ""},
		{"latest", []*unstructured.Unstructured{calico("calico/node:latest")}, "", "Calico", ""},
		{"gke's calico", []*unstructured.Unstructured{withImage(ds("kube-system", "calico-node", "calico-node"), "gke.gcr.io/calico/node:v3.26.3-gke.10")}, "", "Calico", "v3.26.3-gke.10"},
		{"aks's calico", []*unstructured.Unstructured{calico("mcr.microsoft.com/oss/calico/node:v3.28.2")}, "", "Calico", "v3.28.2"},
		{"calico enterprise", []*unstructured.Unstructured{calico("quay.io/tigera/cnx-node:v3.21.0")}, "", "Calico", ""},
		{"canal", []*unstructured.Unstructured{withImage(ds("kube-system", "canal", "calico-node"), "calico/node:v3.30.1")}, "", "Canal", "v3.30.1"},
		{"cilium", []*unstructured.Unstructured{withImage(ds("kube-system", "cilium", "cilium-agent"), "quay.io/cilium/cilium:v1.20.0")}, "", "Cilium", "v1.20.0"},
		{"isovalent cilium", []*unstructured.Unstructured{withImage(ds("kube-system", "cilium", "cilium-agent"), "quay.io/isovalent/cilium:v1.18.3-cee.1")}, "", "Cilium", ""},
		{"antrea", []*unstructured.Unstructured{withImage(ds("kube-system", "antrea-agent", "antrea-agent"), "antrea/antrea-agent-ubuntu:v2.7.0")}, "", "Antrea", "v2.7.0"},
		{"antrea before v2", []*unstructured.Unstructured{withImage(ds("kube-system", "antrea-agent", "antrea-agent"), "antrea/antrea-ubuntu:v1.13.0")}, "", "Antrea", "v1.13.0"},
		{"vmware's antrea", []*unstructured.Unstructured{withImage(ds("kube-system", "antrea-agent", "antrea-agent"), "projects.registry.vmware.com/antreainterworking/antrea-advanced-debian:v1.7.1_vmware.3")}, "", "Antrea", ""},
		{"antrea", []*unstructured.Unstructured{withImage(ds("kube-system", "antrea-agent", "antrea-agent"), "antrea/antrea-agent-ubuntu:v2.7.0")}, "", "Antrea", "v2.7.0"},
		{"antrea before v2", []*unstructured.Unstructured{withImage(ds("kube-system", "antrea-agent", "antrea-agent"), "antrea/antrea-ubuntu:v1.13.0")}, "", "Antrea", "v1.13.0"},
		{"vmware's antrea", []*unstructured.Unstructured{withImage(ds("kube-system", "antrea-agent", "antrea-agent"), "projects.registry.vmware.com/antreainterworking/antrea-advanced-debian:v1.7.1_vmware.3")}, "", "Antrea", ""},
		{"gke dataplane v2", []*unstructured.Unstructured{withImage(ds("kube-system", "anetd", "cilium-agent"), "gke.gcr.io/cilium/cilium:v1.14.0-gke.1")}, "v1.36.0-gke.4447000", "GKE Dataplane V2", "v1.36.0-gke.4447000"},
		{"gke dataplane v2 without a server version", []*unstructured.Unstructured{ds("kube-system", "anetd", "cilium-agent")}, "", "GKE Dataplane V2", ""},
	}
	for _, c := range cases {
		got, images := Versions(c.objs, c.server)
		if got[c.engine] != c.want {
			t.Errorf("%s: %s at %q, want %q", c.name, c.engine, got[c.engine], c.want)
		}
		if _, ok := images[c.engine]; !ok {
			t.Errorf("%s: no image recorded for %s", c.name, c.engine)
		}
	}
	// an idle DaemonSet, which Detect skips, has no version either
	if got, _ := Versions([]*unstructured.Unstructured{withReady(calico("calico/node:v3.32.0"), 0)}, ""); len(got) != 0 {
		t.Errorf("an idle engine: got %v, want none", got)
	}
}

// check that Cilium's settings are read from cilium-config in kube-system, only the keys the table reads, and a missing ConfigMap leaves Cilium out
func TestSettings(t *testing.T) {
	cm := func(ns string, data map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"namespace": ns, "name": "cilium-config"}, "data": data}}
	}
	got := Settings([]*unstructured.Unstructured{cm("kube-system", map[string]any{"enable-k8s-cluster-network-policy": "true", "tunnel": "vxlan"})})
	if len(got["Cilium"]) != 1 || got["Cilium"]["enable-k8s-cluster-network-policy"] != "true" {
		t.Errorf("on: %v", got)
	}
	// a ConfigMap without the key gives Cilium with no settings, which isnt the same as not read
	if got := Settings([]*unstructured.Unstructured{cm("kube-system", map[string]any{"tunnel": "vxlan"})}); got["Cilium"] == nil || len(got["Cilium"]) != 0 {
		t.Errorf("missing key: %v", got)
	}
	// one outside kube-system is an app's
	if got := Settings([]*unstructured.Unstructured{cm("shop", map[string]any{"enable-k8s-cluster-network-policy": "true"})}); len(got) != 0 {
		t.Errorf("in shop: %v", got)
	}
	if !IsSettingsConfigMap("cilium-config") || IsSettingsConfigMap("coredns") {
		t.Error("IsSettingsConfigMap")
	}
}

// check that Antrea's controller gates are read from antrea-controller.conf in antrea-config, a gate left to AllAlpha is neither on nor off, and a file thats empty, as with only its keys kept, leaves Antrea out
func TestAntreaSettings(t *testing.T) {
	cm := func(conf string) []*unstructured.Unstructured {
		return []*unstructured.Unstructured{{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"namespace": "kube-system", "name": "antrea-config"},
			"data":     map[string]any{"antrea-agent.conf": "featureGates:\n  AdminNetworkPolicy: true\n", "antrea-controller.conf": conf}}}}
	}
	const anp, cnp = AntreaGate + "AdminNetworkPolicy", AntreaGate + "ClusterNetworkPolicy"
	got := Settings(cm("# FeatureGates\nfeatureGates:\n  AdminNetworkPolicy: true\n  ClusterNetworkPolicy: false\n  Traceflow: true\n"))
	if len(got["Antrea"]) != 2 || got["Antrea"][anp] != "true" || got["Antrea"][cnp] != "false" {
		t.Errorf("set: %v", got)
	}
	// the shipped file sets no gate, each one is commented out, so Antrea has no settings, which isnt the same as not read
	if got := Settings(cm("featureGates:\n#  AdminNetworkPolicy: false\n")); got["Antrea"] == nil || len(got["Antrea"]) != 0 {
		t.Errorf("unset: %v", got)
	}
	if got := Settings(cm("featureGates:\n  AllAlpha: true\n  AdminNetworkPolicy: false\n")); got["Antrea"][anp] != "false" || got["Antrea"][cnp] != AntreaAllAlpha {
		t.Errorf("AllAlpha: %v", got)
	}
	// only the keys kept, or a file that isnt YAML, cant be read
	for _, conf := range []string{"", "featureGates: [", "featureGates:\n  AdminNetworkPolicy: maybe\n"} {
		if got := Settings(cm(conf)); got["Antrea"] != nil {
			t.Errorf("%q: %v", conf, got)
		}
	}
	if !IsSettingsConfigMap("antrea-config") {
		t.Error("IsSettingsConfigMap")
	}
}

// check that OVN-Kubernetes's switch is read from ovnkube-node's flag or env upstream, and from ovnkube.conf on OpenShift, a flag beating the file, and OpenShift without its ConfigMap left out
func TestOVNSettings(t *testing.T) {
	const on = OVNANPSetting
	// withEnv takes a DaemonSet and gives its container env
	withEnv := func(o *unstructured.Unstructured, env ...any) *unstructured.Unstructured {
		cs, _, _ := unstructured.NestedSlice(o.Object, "spec", "template", "spec", "containers")
		cs[0].(map[string]any)["env"] = env
		_ = unstructured.SetNestedSlice(o.Object, cs, "spec", "template", "spec", "containers")
		return o
	}
	upstream := func(args ...any) *unstructured.Unstructured {
		return ds("ovn-kubernetes", "ovnkube-node", "ovnkube-controller", args...)
	}
	openshift := ds("openshift-ovn-kubernetes", "ovnkube-node", "ovnkube-controller", "-c", "exec /usr/bin/ovnkube --config-file=/run/ovnkube-config/ovnkube.conf")
	conf := func(c string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"namespace": "openshift-ovn-kubernetes", "name": "ovnkube-config"}, "data": map[string]any{"ovnkube.conf": c}}}
	}
	const shipped = "[default]\nmtu=\"1400\"\n\n[ovnkubernetesfeature]\nenable-egress-ip=true\nenable-admin-network-policy=true\n"
	// the cases, each with the objects, the value wanted, and whether OVN-Kubernetes has settings at all and the key
	cases := []struct {
		name      string
		objs      []*unstructured.Unstructured
		read, has bool
		want      string
	}{
		{"upstream flag", []*unstructured.Unstructured{upstream("--enable-admin-network-policy")}, true, true, "true"},
		{"upstream flag false", []*unstructured.Unstructured{upstream("--enable-admin-network-policy=false")}, true, true, "false"},
		{"upstream env", []*unstructured.Unstructured{withEnv(upstream(), map[string]any{"name": "OVN_ADMIN_NETWORK_POLICY_ENABLE", "value": "true"})}, true, true, "true"},
		{"upstream env empty", []*unstructured.Unstructured{withEnv(upstream(), map[string]any{"name": "OVN_ADMIN_NETWORK_POLICY_ENABLE", "value": ""})}, true, true, "false"},
		{"upstream env from a ConfigMap", []*unstructured.Unstructured{withEnv(upstream(), map[string]any{"name": "OVN_ADMIN_NETWORK_POLICY_ENABLE", "valueFrom": map[string]any{}})}, true, true, OVNEnvFrom},
		{"upstream unset", []*unstructured.Unstructured{upstream()}, true, false, ""},
		{"openshift", []*unstructured.Unstructured{openshift, conf(shipped)}, true, true, "true"},
		{"openshift before 4.16", []*unstructured.Unstructured{openshift, conf("[ovnkubernetesfeature]\nenable-egress-ip=true\n")}, true, false, ""},
		{"a flag beats the file", []*unstructured.Unstructured{ds("openshift-ovn-kubernetes", "ovnkube-node", "ovnkube-controller", "--enable-admin-network-policy=false"), conf(shipped)}, true, true, "false"},
		{"the key in another section", []*unstructured.Unstructured{openshift, conf("[default]\nenable-admin-network-policy=true\n")}, true, false, ""},
		{"openshift without its ConfigMap", []*unstructured.Unstructured{openshift}, false, false, ""},
		{"openshift with only its keys", []*unstructured.Unstructured{openshift, conf("")}, false, false, ""},
	}
	for _, c := range cases {
		got := Settings(c.objs)
		st, read := got[OVNKubernetes]
		v, has := st[on]
		if read != c.read || has != c.has || v != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
	if ns, name := SettingsConfigMapFor(OVNKubernetes, []*unstructured.Unstructured{upstream()}); name != "" {
		t.Errorf("upstream needs no ConfigMap: %s/%s", ns, name)
	}
	if ns, name := SettingsConfigMapFor(OVNKubernetes, []*unstructured.Unstructured{openshift}); ns+"/"+name != "openshift-ovn-kubernetes/ovnkube-config" {
		t.Errorf("openshift: %s/%s", ns, name)
	}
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
		{"ovn-kubernetes", []*unstructured.Unstructured{ds("ovn-kubernetes", "ovnkube-node", "ovnkube-controller")}, "OVN-Kubernetes"},
		{"openshift's ovn-kubernetes", []*unstructured.Unstructured{ds("openshift-ovn-kubernetes", "ovnkube-node", "ovnkube-controller"), ds("openshift-ovn-kubernetes", "ovnkube-node-dpu-host", "ovnkube-controller")}, "OVN-Kubernetes"},
		{"ovn-kubernetes not ready", []*unstructured.Unstructured{withReady(ds("openshift-ovn-kubernetes", "ovnkube-node", "ovnkube-controller"), 0)}, None},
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
		{"kindnet before policies by digest", []*unstructured.Unstructured{kindnet("docker.io/kindest/kindnetd:v20230511-dc714da8@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")}, None},
		{"kindnet by digest only", []*unstructured.Unstructured{kindnet("docker.io/kindest/kindnetd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")}, None},
		{"kindnet without a date tag", []*unstructured.Unstructured{kindnet("kindest/kindnetd:latest")}, None},
		{"kindnet after policies by digest", []*unstructured.Unstructured{kindnet("docker.io/kindest/kindnetd:v20240813-c6f155d6@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")}, "kindnet"},
		{"kindnet on a registry port", []*unstructured.Unstructured{kindnet("localhost:5000/kindest/kindnetd:v20240513-cd2ac642")}, None},
		{"kindnet mirrored before policies", []*unstructured.Unstructured{kindnet("registry.acme.io/mirror/kindnetd:v20240513-cd2ac642")}, None},
		{"kindnet standalone by digest only", []*unstructured.Unstructured{kindnet("ghcr.io/aojea/kindnetd@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")}, "kindnet"},
		{"kindnet policies off", []*unstructured.Unstructured{kindnet("ghcr.io/aojea/kindnetd:v1.8.0", "--network-policy=false")}, None},
		// an engine's name in an app's namespace isnt the cluster's
		{"other namespace", []*unstructured.Unstructured{ds("shop", "cilium", "cilium")}, None},
		{"ovnkube-node in an app's namespace", []*unstructured.Unstructured{ds("shop", "ovnkube-node", "ovnkube-controller")}, None},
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
