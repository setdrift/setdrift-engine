package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
)

// check that the source's shape keeps the versions the profile read for its components, and leaves out those it didnt
func TestSourceShapeComponentVersions(t *testing.T) {
	snap := writeSnap(t, "export", "v0.7.0", "gke",
		deployment("external-dns", "external-dns", "registry.k8s.io/external-dns/external-dns:v0.21.0"),
		deployment("kube-system", "kube-dns", "gke.gcr.io/k8s-dns-kube-dns@sha256:0123abcd"))
	root := t.TempDir()
	cluster := filepath.Join(root, "clusters", "shop-prod")
	if err := os.MkdirAll(filepath.Join(root, snapshotsDir), 0o750); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(snap) //#nosec G304 -- the test's own snapshot
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, snapshotsDir, "2026-12-26T100000Z-shop-prod.pb"), string(raw))
	sh := sourceShape(cluster, &kustomize.ExportInfo{ExportedAt: "2026-12-26T10:00:00Z"})
	if !slices.Contains(sh.Components, "external-dns") {
		t.Fatalf("components %q, want external-dns", sh.Components)
	}
	if want := map[string]string{"external-dns": "v0.21.0"}; !maps.Equal(sh.ComponentVersions, want) {
		t.Errorf("versions %v, want %v", sh.ComponentVersions, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
