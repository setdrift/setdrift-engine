// tests that the profile names the platform components the clouds run in their clusters, by image or by the cloud's own workload for one it runs from another's image

package profile

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// workloadDoc gives back a workload of the kind, namespace and name with one container of the image and args
func workloadDoc(kind, ns, name, image string, args ...string) string {
	return fmt.Sprintf(`
apiVersion: apps/v1
kind: %s
metadata: {name: %s, namespace: %s}
spec:
  template:
    spec:
      containers:
      - name: main
        image: %s
        args: %s
`, kind, name, ns, image, list(args))
}

// list gives back strings as a JSON list, which YAML reads too
func list(s []string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// check that each cloud's platform components are listed under their own names, that the same images run as the user's own keep the upstream name, and that a CSI driver nothing uses isnt listed
func TestBuildPlatformComponents(t *testing.T) {
	p := Build(objects(t,
		// GKE's Dataplane V2 and logging agent, from Cilium's and Fluent Bit's images, one per node size
		workloadDoc("DaemonSet", "kube-system", "anetd", "gke.gcr.io/gke-release/cilium/cilium:v1.17.6-gke.1"),
		workloadDoc("DaemonSet", "kube-system", "anetd-xl", "gke.gcr.io/gke-release/cilium/cilium:v1.17.6-gke.1"),
		workloadDoc("DaemonSet", "kube-system", "fluentbit-gke-max", "gke.gcr.io/gke-release/fluent-bit:v1.8.12-gke.1"),
		// the same images run as the shop's own, outside kube-system or by another name
		workloadDoc("DaemonSet", "shop", "log-agent", "cr.fluentbit.io/fluent/fluent-bit:4.0.3"),
		workloadDoc("DaemonSet", "acme-system", "anetd", "quay.io/cilium/cilium:v1.18.2"),
		workloadDoc("DaemonSet", "kube-system", "kube-dns-cache", "gke.gcr.io/gke-release/k8s-dns-node-cache:1.26.4-gke.1"),
		workloadDoc("Deployment", "kube-system", "kube-dns", "gke.gcr.io/gke-release/kubedns:1.26.4-gke.1", "--domain=cluster.local."),
		workloadDoc("DaemonSet", "kube-system", "filestore-node", "gke.gcr.io/gke-release/gcp-filestore-csi-driver:v1.8.4-gke.1"),
		workloadDoc("DaemonSet", "kube-system", "gcsfusecsi-node", "gke.gcr.io/gke-release/gcs-fuse-csi-driver:v1.18.0-gke.1"),
		workloadDoc("DaemonSet", "kube-system", "csi-secrets-store-gke", "gke.gcr.io/gke-release/secret_manager_csi/driver:v1.5.0-gke.1"),
		// AKS's add-ons
		workloadDoc("DaemonSet", "kube-system", "cilium", "mcr.microsoft.com/containernetworking/cilium/cilium-distroless:v1.17.7-250925"),
		workloadDoc("DaemonSet", "kube-system", "csi-azurefile-node", "mcr.microsoft.com/oss/v2/kubernetes-csi/azurefile-csi:v1.33.5"),
		workloadDoc("DaemonSet", "kube-system", "aks-secrets-store-csi-driver", "mcr.microsoft.com/oss/v2/kubernetes-csi/secrets-store/driver:v1.5.3"),
		workloadDoc("Deployment", "gatekeeper-system", "gatekeeper-controller", "mcr.microsoft.com/oss/v2/open-policy-agent/gatekeeper:v3.20.1-1"),
		workloadDoc("Deployment", "kube-system", "azure-policy", "mcr.microsoft.com/azure-policy/v2/policy-kubernetes-addon-prod:1.14.2"),
		workloadDoc("Deployment", "kube-system", "ama-metrics", "mcr.microsoft.com/azuremonitor/containerinsights/ciprod/prometheus-collector/images:6.24.0-main"),
		workloadDoc("DaemonSet", "kube-system", "ama-logs", "mcr.microsoft.com/azuremonitor/containerinsights/ciprod:3.1.30"),
		workloadDoc("DaemonSet", "kube-system", "retina-agent", "mcr.microsoft.com/containernetworking/retina-agent:v1.0.0"),
		// EKS's CloudWatch Observability add-on
		workloadDoc("Deployment", "amazon-cloudwatch", "amazon-cloudwatch-observability-controller-manager", "602401143452.dkr.ecr.us-east-2.amazonaws.com/eks/observability/cloudwatch-agent-operator:3.0.0"),
		// a volume on Filestore, the only CSI driver of the three running that anything uses
		`
apiVersion: v1
kind: PersistentVolume
metadata: {name: shop-files}
spec: {csi: {driver: filestore.csi.storage.gke.io, volumeHandle: modeInstance/us-central1-a/shop/files}}
`,
	))
	var got []string
	// going over the components, each as role, name and where it was found
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	want := []string{
		"cni azure-cni-cilium <- apps/DaemonSet kube-system/cilium",
		"cni cilium <- apps/DaemonSet acme-system/anetd",
		"cni gke-dataplane-v2 <- apps/DaemonSet kube-system/anetd",
		"dns kube-dns <- apps/Deployment kube-system/kube-dns",
		"dns node-local-dns <- apps/DaemonSet kube-system/kube-dns-cache",
		"observability amazon-cloudwatch-observability <- apps/Deployment amazon-cloudwatch/amazon-cloudwatch-observability-controller-manager",
		"observability azure-managed-prometheus <- apps/Deployment kube-system/ama-metrics",
		"observability azure-monitor-container-insights <- apps/DaemonSet kube-system/ama-logs",
		"observability fluent-bit <- apps/DaemonSet shop/log-agent",
		"observability gke-cloud-logging <- apps/DaemonSet kube-system/fluentbit-gke-max",
		"observability retina <- apps/DaemonSet kube-system/retina-agent",
		"policy azure-policy <- apps/Deployment kube-system/azure-policy",
		"policy gatekeeper <- apps/Deployment gatekeeper-system/gatekeeper-controller",
		"secrets gke-secret-manager <- apps/DaemonSet kube-system/csi-secrets-store-gke",
		"secrets secrets-store-csi-driver <- apps/DaemonSet kube-system/aks-secrets-store-csi-driver",
		"storage gcp-filestore-csi-driver <- apps/DaemonSet kube-system/filestore-node",
	}
	// checking if each is listed once under its own name
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}
	// checking if the network plugins are named by the clouds' names in the order read, and GKE's kube-dns gives the cluster domain
	if p.Network.Cni != "cilium, gke-dataplane-v2, azure-cni-cilium" || p.Dns.ClusterDomain != "cluster.local" {
		t.Errorf("cni %q, cluster domain %q", p.Network.Cni, p.Dns.ClusterDomain)
	}
}

// check that the EKS VPC CNI's network policy agent notes network policy only when its switched on
func TestBuildVPCCNINetworkPolicy(t *testing.T) {
	for _, c := range []struct {
		arg  string
		want []string
	}{
		{"--enable-network-policy=true", []string{"network policy"}},
		{"--enable-network-policy=false", nil},
	} {
		p := Build(objects(t, workloadDoc("DaemonSet", "kube-system", "aws-node", "602401143452.dkr.ecr.us-east-2.amazonaws.com/amazon/aws-network-policy-agent:v1.5.0-eksbuild.2", c.arg, "--enable-ipv6=false")))
		// checking if the setting is noted as expected, and the agent isnt listed as a component of its own
		if !slices.Equal(p.Network.CniSettings, c.want) || len(p.Components) != 0 {
			t.Errorf("%s: settings %v, components %v", c.arg, p.Network.CniSettings, p.Components)
		}
	}
}

// check that ImageVersions gives every workload's version of a component, whichever workload runs which, an empty one for a digest or a tag that isnt a version, and leaves out what isnt a workload, like a Pod or another group's Deployment
func TestImageVersions(t *testing.T) {
	const old, current, digest = "registry.k8s.io/external-dns/external-dns:v0.21.0", "registry.k8s.io/external-dns/external-dns:v0.22.0", "registry.k8s.io/external-dns/external-dns@sha256:0123abcd"
	for _, c := range []struct {
		name            string
		public, private string
		want            []string
	}{
		{"0.22 then 0.21", current, old, []string{"v0.22.0", "v0.21.0"}},
		{"0.21 then 0.22", old, current, []string{"v0.21.0", "v0.22.0"}},
		{"tagged then digest", current, digest, []string{"v0.22.0", ""}},
		{"digest then tagged", digest, current, []string{"", "v0.22.0"}},
		{"latest", "registry.k8s.io/external-dns/external-dns:latest", current, []string{"", "v0.22.0"}},
		{"one version", current, current, []string{"v0.22.0", "v0.22.0"}},
	} {
		objs := objects(t, workloadDoc("Deployment", "external-dns", "dns-public", c.public), workloadDoc("StatefulSet", "external-dns", "dns-private", c.private), "apiVersion: v1\nkind: Pod\nmetadata: {name: dns, namespace: external-dns}\nspec: {containers: [{name: main, image: "+old+"}]}",
			"apiVersion: shop.example.com/v1\nkind: Deployment\nmetadata: {name: dns, namespace: external-dns}\nspec: {template: {spec: {containers: [{name: main, image: "+old+"}]}}}")
		if got := ImageVersions(objs); len(got) != 1 || !slices.Equal(got["external-dns"], c.want) {
			t.Errorf("%s: versions %v, want external-dns %q", c.name, got, c.want)
		}
	}
}

// check that the feature table gates gaps on a version only in rows the profile lists by image, since a gap gated on a version reads the version the profile read from its image
func TestGatedFeaturesAreComponents(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	byImage := map[string]bool{}
	for _, k := range components {
		byImage[k.name] = true
	}
	for _, f := range m.Features {
		for d, e := range f.On {
			for _, g := range e.Lost {
				if (g.SourceBelow != "" || g.SourceAtLeast != "") && !byImage[f.Name] {
					t.Errorf("features.yaml: %s: targets %s, a lost entry is gated on a version, but the profile doesn't list %s from an image, so its version is never known", f.Name, d, f.Name)
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
