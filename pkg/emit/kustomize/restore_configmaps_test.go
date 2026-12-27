// tests RESTORE.md's warning for a kube-system ConfigMap with the name of one a platform keeps, like coredns

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// restoreOf takes the source's platform and the resources, exports them and gives back RESTORE.md
func restoreOf(t *testing.T, plat string, rs ...*snapshotv1alpha1.Resource) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "shop", Platform: plat},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Resources: rs,
	}
	dir := t.TempDir()
	if err := (Emitter{SourceContext: "shop-ctx"}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return readFile(t, ClusterDir(dir, "shop"), "RESTORE.md")
}

// configMap builds a ConfigMap resource with the labels, as JSON
func configMap(ns, name, labels string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: ns, Name: name,
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + name + `","namespace":"` + ns + `","labels":{` + labels + `}},"data":{"Corefile":".:53 {}"}}`}
}

// check that an EKS Auto Mode export's own coredns is warned about on EKS standard and AKS, with the file to take out
func TestRestoreCoreDNSWarning(t *testing.T) {
	got := restoreOf(t, "eks", configMap("kube-system", "coredns", ""), configMap("shop", "coredns", ""))
	for _, want := range []string{
		"**AKS and EKS standard keep a ConfigMap of this name, `kube-system/coredns`.**",
		"On EKS standard, applying it replaces the CoreDNS add-on's Corefile, which can break cluster DNS.",
		"AKS puts its own back, so the change is lost, and cluster DNS can break until it does.",
		"take `configmap/coredns.yaml` out of `namespaces/kube-system/kustomization.yaml`",
		"On EKS standard, put what it adds in the CoreDNS add-on's `corefile` configuration value.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q", want)
		}
	}
	if strings.Contains(got, "On AKS, AKS puts") {
		t.Error("AKS named twice")
	}
	if strings.Contains(got, "shop/coredns") {
		t.Error("shop/coredns warned about")
	}
}

// check that EKS's own coredns names only the platforms that aren't the source's, and a ConfigMap no platform keeps gets no warning
func TestRestoreCoreDNSOwnPlatform(t *testing.T) {
	got := restoreOf(t, "eks", configMap("kube-system", "coredns", `"eks.amazonaws.com/component":"coredns"`))
	if !strings.Contains(got, "**AKS keeps a ConfigMap of this name, `kube-system/coredns`.**") || strings.Contains(got, "On EKS standard") {
		t.Errorf("EKS's own coredns:\n%s", got)
	}
	if got := restoreOf(t, "eks", configMap("kube-system", "shop-config", "")); strings.Contains(got, "ConfigMap of this name") {
		t.Errorf("shop-config:\n%s", got)
	}
}

// check that a coredns-custom from kind gets a note to merge it on AKS, not a warning, and one from AKS gets none
func TestRestoreCoreDNSCustom(t *testing.T) {
	got := restoreOf(t, "kind", configMap("kube-system", "coredns-custom", ""))
	for _, want := range []string{
		"**On AKS, ConfigMap `kube-system/coredns-custom` takes effect.** AKS's CoreDNS imports its `.server` and `.override` entries. Check",
		"Check them, merge them with the new cluster's own, then run `kubectl -n kube-system rollout restart deployment coredns`.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q", want)
		}
	}
	if strings.Contains(got, "ConfigMap of this name") || strings.Contains(got, "break") || strings.Count(got, "effect") != 1 {
		t.Errorf("coredns-custom warned about:\n%s", got)
	}
	if got := restoreOf(t, "aks", configMap("kube-system", "coredns-custom", "")); strings.Contains(got, "coredns-custom") {
		t.Errorf("AKS's own coredns-custom:\n%s", got)
	}
}

// kubeDNS builds a kube-dns ConfigMap resource with the data, as JSON
func kubeDNS(data string) *snapshotv1alpha1.Resource {
	return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "kube-system", Name: "kube-dns",
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"kube-dns","namespace":"kube-system"},"data":{` + data + `}}`}
}

// check that a kube-dns from kubeadm gets a note to merge it on GKE Standard and one that Autopilot ignores it, not a warning, and an empty one gets none
func TestRestoreKubeDNS(t *testing.T) {
	stub := `"stubDomains":"{\"acme.example\": [\"10.0.0.2\"]}"`
	got := restoreOf(t, "kubeadm", kubeDNS(stub))
	for _, want := range []string{
		"**On GKE standard, ConfigMap `kube-system/kube-dns` can take effect.** GKE's kube-dns reads its `stubDomains` and `upstreamNameservers`",
		"With kube-dns or Cloud DNS in cluster scope, check them and merge them with the new cluster's own",
		"**On GKE Autopilot, ConfigMap `kube-system/kube-dns` is ignored.** Autopilot doesn't use kube-dns",
		"Cloud DNS forwarding zone for each stub domain",
		"and one for each domain you relied on the upstream name servers for. Don't use an outbound server policy for them",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q", want)
		}
	}
	if strings.Contains(got, "ConfigMap of this name") || strings.Contains(got, "break") || strings.Contains(got, "kube-dns takes effect") || strings.Contains(got, "GKE autopilot") {
		t.Errorf("kube-dns warned about:\n%s", got)
	}
	// checking a GKE export names only Autopilot, which ignores it, and an empty one gets nothing
	got = restoreOf(t, "gke", kubeDNS(stub))
	if strings.Contains(got, "On GKE standard") || !strings.Contains(got, "On GKE Autopilot, ConfigMap `kube-system/kube-dns` is ignored") {
		t.Errorf("GKE's own kube-dns:\n%s", got)
	}
	if got := restoreOf(t, "kubeadm", kubeDNS("")); strings.Contains(got, "kube-system/kube-dns") {
		t.Errorf("empty kube-dns:\n%s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
