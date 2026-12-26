package main

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/profile"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// componentsExport takes the test and the images of the source's ExternalDNS workloads, one Deployment each, and writes a small EKS export whose snapshot's profile lists them, giving back its cluster directory
func componentsExport(t *testing.T, images ...string) string {
	t.Helper()
	root := t.TempDir()
	cluster := filepath.Join(root, "clusters", "shop-eks")
	files := map[string]string{
		".setdrift-export":                        "cluster: shop-eks\nexportedAt: \"2026-12-26T10:00:00Z\"\nplatformDir: platform/aws/eks\n",
		"kustomization.yaml":                      "resources:\n- namespaces/shop\n",
		"namespaces/shop/kustomization.yaml":      "resources:\n- configmap/web-page.yaml\n",
		"namespaces/shop/configmap/web-page.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web-page, namespace: shop}\ndata: {index.html: hello}\n",
	}
	for f, body := range files {
		writeFile(t, filepath.Join(cluster, filepath.FromSlash(f)), body)
	}
	var ros []*resource.Object
	for i, image := range images {
		ros = append(ros, resource.New(&unstructured.Unstructured{Object: deployment("external-dns", "dns-"+string(rune('a'+i)), image)}))
	}
	// invoking profile.Build for the profile a snapshot of these workloads keeps, its defined in pkg/profile
	snap := &snapshotv1alpha1.Snapshot{
		SchemaVersion: snapshot.SchemaVersion,
		Cluster:       &snapshotv1alpha1.Cluster{Name: "shop-eks", Platform: "eks"},
		Inventory:     &snapshotv1alpha1.Inventory{Profile: profile.Build(ros)},
	}
	body, err := snapshot.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, snapshotsDir), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, snapshotsDir, "2026-12-26T100000Z-shop-eks.pb"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return cluster
}

// check that the source's shape keeps the version the profile read for a component, and leaves out one whose workloads run two
func TestSourceShapeComponentVersions(t *testing.T) {
	info := &kustomize.ExportInfo{ExportedAt: "2026-12-26T10:00:00Z"}
	sh := sourceShape(componentsExport(t, "registry.k8s.io/external-dns/external-dns:v0.21.0"), info)
	if want := map[string]string{"external-dns": "v0.21.0"}; !maps.Equal(sh.ComponentVersions, want) {
		t.Errorf("one version: versions %v, want %v", sh.ComponentVersions, want)
	}
	sh = sourceShape(componentsExport(t, "registry.k8s.io/external-dns/external-dns:v0.21.0", "registry.k8s.io/external-dns/external-dns:v0.22.0"), info)
	if _, ok := sh.ComponentVersions["external-dns"]; ok || len(sh.Components) != 1 {
		t.Errorf("two versions: components %q, versions %v, want external-dns without a version", sh.Components, sh.ComponentVersions)
	}
}

// check that translate's README says ExternalDNS's --policy gap for a source below 0.22 or one running two versions, in either order, and leaves it out at 0.22, while the annotation prefix and TXT owner gaps are said every time
func TestTranslateExternalDNSVersionGate(t *testing.T) {
	const old, current = "registry.k8s.io/external-dns/external-dns:v0.21.0", "registry.k8s.io/external-dns/external-dns:v0.22.0"
	for _, c := range []struct {
		name   string
		images []string
		policy bool
	}{
		{"0.22", []string{current}, false},
		{"0.21", []string{old}, true},
		{"0.21 then 0.22", []string{old, current}, true},
		{"0.22 then 0.21", []string{current, old}, true},
	} {
		cluster := componentsExport(t, c.images...)
		out, _, err := runTranslate(cluster, "--to", "gke")
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out)
		}
		raw, _ := os.ReadFile(filepath.Join(cluster, "translations", "te2g", "README.md"))
		// the README may wrap its lines, so its words are compared without the breaks
		readme := strings.Join(strings.Fields(string(raw)), " ")
		if !strings.Contains(readme, "The export uses ExternalDNS") || !strings.Contains(readme, "--annotation-prefix=external-dns.alpha.kubernetes.io/") || !strings.Contains(readme, "--txt-owner-id") {
			t.Errorf("%s: no ExternalDNS note with the prefix and TXT owner gaps:\n%s", c.name, raw)
		}
		if got := strings.Contains(readme, "won't start without `--policy`"); got != c.policy {
			t.Errorf("%s: --policy gap said %v, want %v:\n%s", c.name, got, c.policy, raw)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
