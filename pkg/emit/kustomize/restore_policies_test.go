package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check RESTORE.md names the engine each policy kind needs, and a kind SetDrift doesnt know, and leaves NetworkPolicy to its own check
func TestRestorePolicyEngines(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod", Platform: "aks"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy", Namespace: "shop", Name: "deny-all",
				ManifestJson: `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"deny-all","namespace":"shop"},"spec":{"podSelector":{}}}`},
			{ApiVersion: "cilium.io/v2", Kind: "CiliumNetworkPolicy", Namespace: "shop", Name: "allow-dns",
				ManifestJson: `{"apiVersion":"cilium.io/v2","kind":"CiliumNetworkPolicy","metadata":{"name":"allow-dns","namespace":"shop"},"spec":{"endpointSelector":{}}}`},
			{ApiVersion: "crd.antrea.io/v1beta1", Kind: "ClusterNetworkPolicy", Name: "isolate",
				ManifestJson: `{"apiVersion":"crd.antrea.io/v1beta1","kind":"ClusterNetworkPolicy","metadata":{"name":"isolate"},"spec":{}}`},
		},
	}
	dir := t.TempDir()
	if err := (Emitter{SourceContext: "prod-ctx"}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	got := readFile(t, ClusterDir(dir, "prod"), "RESTORE.md")
	for _, want := range []string{
		"Network policy engines",
		"| `CiliumNetworkPolicy.cilium.io` | 1 | Cilium |",
		"| `ClusterNetworkPolicy.crd.antrea.io` | 1 | not known to SetDrift",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md misses %q", want)
		}
	}
	if strings.Contains(got, "`NetworkPolicy.networking.k8s.io`") {
		t.Error("NetworkPolicy has its own check, it isnt listed")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
