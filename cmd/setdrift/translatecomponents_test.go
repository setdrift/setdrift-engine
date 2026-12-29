package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
	var rs []*snapshotv1alpha1.Resource
	for i, image := range images {
		name := "dns-" + string(rune('a'+i))
		d := deployment("external-dns", name, image)
		ros = append(ros, resource.New(&unstructured.Unstructured{Object: d}))
		m, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		rs = append(rs, &snapshotv1alpha1.Resource{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "external-dns", Name: name, ManifestJson: string(m)})
	}
	// invoking profile.Build for the profile a snapshot of these workloads keeps, its defined in pkg/profile
	snap := &snapshotv1alpha1.Snapshot{
		SchemaVersion: snapshot.SchemaVersion,
		Cluster:       &snapshotv1alpha1.Cluster{Name: "shop-eks", Platform: "eks"},
		Inventory:     &snapshotv1alpha1.Inventory{Profile: profile.Build(ros)},
		Resources:     rs,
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

// check that the source's shape keeps a component's version only when its workloads run one, and leaves it out for two versions or a digest, in either order
func TestSourceShapeComponentVersions(t *testing.T) {
	const old, current, digest = "registry.k8s.io/external-dns/external-dns:v0.21.0", "registry.k8s.io/external-dns/external-dns:v0.22.0", "registry.k8s.io/external-dns/external-dns@sha256:0123abcd"
	info := &kustomize.ExportInfo{ExportedAt: "2026-12-26T10:00:00Z"}
	for _, c := range []struct {
		name   string
		images []string
		want   string
	}{
		{"one version", []string{old}, "v0.21.0"},
		{"one version twice", []string{current, current}, "v0.22.0"},
		{"0.21 then 0.22", []string{old, current}, ""},
		{"0.22 then 0.21", []string{current, old}, ""},
		{"tagged then digest", []string{current, digest}, ""},
		{"digest then tagged", []string{digest, current}, ""},
	} {
		sh := sourceShape(componentsExport(t, c.images...), info)
		if got, ok := sh.ComponentVersions["external-dns"]; got != c.want || ok != (c.want != "") || !slices.Contains(sh.Components, "external-dns") {
			t.Errorf("%s: components %q, versions %v, want external-dns at %q", c.name, sh.Components, sh.ComponentVersions, c.want)
		}
	}
}

// check that oneVersion gives the version only when the workloads and the profile agree on one, and leaves it unknown when the profile lists another or its tag isnt a version
func TestOneVersion(t *testing.T) {
	for _, c := range []struct {
		name     string
		versions []string
		listed   string
		want     string
	}{
		{"workloads and profile agree", []string{"v0.22.0"}, "v0.22.0", "v0.22.0"},
		{"profile lists none", []string{"v0.22.0"}, "", "v0.22.0"},
		{"profile lists another", []string{"v0.22.0"}, "v0.21.0", ""},
		{"profile's tag isnt a version", []string{"v0.22.0"}, "latest", ""},
		{"no workloads", nil, "v0.22.0", ""},
		{"workloads disagree", []string{"v0.22.0", "v0.21.0"}, "v0.22.0", ""},
		{"a workload's tag isnt a version", []string{"v0.22.0", ""}, "v0.22.0", ""},
	} {
		if got := oneVersion(c.versions, c.listed); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// check that imageVersions reads only the apps group's workloads, not another group's kind of the same name or a Pod
func TestImageVersionsGroups(t *testing.T) {
	d := deployment("external-dns", "dns", "registry.k8s.io/external-dns/external-dns:v0.22.0")
	m, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "external-dns", Name: "dns", ManifestJson: string(m)},
		{ApiVersion: "shop.example.com/v1", Kind: "Deployment", Namespace: "external-dns", Name: "dns", ManifestJson: strings.Replace(string(m), "v0.22.0", "v0.21.0", 1)},
		{ApiVersion: "v1", Kind: "Pod", Namespace: "external-dns", Name: "dns", ManifestJson: strings.Replace(string(m), "v0.22.0", "v0.21.0", 1)},
	}}
	if got := imageVersions(s); len(got) != 1 || !slices.Equal(got["external-dns"], []string{"v0.22.0"}) {
		t.Errorf("versions %v, want external-dns at v0.22.0 alone", got)
	}
}

// check that a snapshot whose profile lists a component but whose resources dont hold its workload, as when the ownership stage drops one a collected object owns, leaves its version unknown
func TestSourceShapeVersionWithoutWorkload(t *testing.T) {
	cluster := componentsExport(t, "registry.k8s.io/external-dns/external-dns:v0.22.0")
	root := exportRootOf(cluster)
	path := filepath.Join(root, snapshotsDir, "2026-12-26T100000Z-shop-eks.pb")
	raw, err := os.ReadFile(path) //#nosec G304 -- the test's own snapshot
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.Resources = nil
	body, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, path, string(body))
	sh := sourceShape(cluster, &kustomize.ExportInfo{ExportedAt: "2026-12-26T10:00:00Z"})
	if _, ok := sh.ComponentVersions["external-dns"]; ok || !slices.Contains(sh.Components, "external-dns") {
		t.Errorf("components %q, versions %v, want external-dns without a version", sh.Components, sh.ComponentVersions)
	}
}

// check that translate's README says ExternalDNS's --policy gap for a source below 0.22 or one running two versions or a version and a digest, in either order, and leaves it out at 0.22, while the annotation prefix and TXT owner gaps are said every time
func TestTranslateExternalDNSVersionGate(t *testing.T) {
	const old, current, digest = "registry.k8s.io/external-dns/external-dns:v0.21.0", "registry.k8s.io/external-dns/external-dns:v0.22.0", "registry.k8s.io/external-dns/external-dns@sha256:0123abcd"
	for _, c := range []struct {
		name   string
		images []string
		policy bool
	}{
		{"0.22", []string{current}, false},
		{"0.21", []string{old}, true},
		{"0.21 then 0.22", []string{old, current}, true},
		{"0.22 then 0.21", []string{current, old}, true},
		{"0.22 then digest", []string{current, digest}, true},
		{"digest then 0.22", []string{digest, current}, true},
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
