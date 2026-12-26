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
		"**ConfigMap kube-system/coredns has the name of a ConfigMap the platform keeps**",
		"EKS standard (the CoreDNS add-on's Corefile)", "AKS (the Corefile AKS's CoreDNS runs)",
		"can break cluster DNS",
		"take `configmap/coredns.yaml` out of `namespaces/kube-system/kustomization.yaml`",
		"On EKS standard, put what it adds in the CoreDNS add-on's `corefile` configuration value.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q", want)
		}
	}
	if strings.Contains(got, "shop/coredns") {
		t.Error("shop/coredns warned about")
	}
}

// check that EKS's own coredns names only the platforms that aren't the source's, and a ConfigMap no platform keeps gets no warning
func TestRestoreCoreDNSOwnPlatform(t *testing.T) {
	got := restoreOf(t, "eks", configMap("kube-system", "coredns", `"eks.amazonaws.com/component":"coredns"`))
	if !strings.Contains(got, "AKS (the Corefile AKS's CoreDNS runs)") || strings.Contains(got, "EKS standard (") {
		t.Errorf("EKS's own coredns:\n%s", got)
	}
	// checking AKS's coredns-custom on AKS gets none, the new cluster's is the same feature
	if got := restoreOf(t, "aks", configMap("kube-system", "coredns-custom", "")); strings.Contains(got, "has the name of a ConfigMap") {
		t.Errorf("AKS's own coredns-custom:\n%s", got)
	}
	if got := restoreOf(t, "eks", configMap("kube-system", "shop-config", "")); strings.Contains(got, "has the name of a ConfigMap") {
		t.Errorf("shop-config:\n%s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
