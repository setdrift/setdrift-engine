// tests that a file yaml.v3 refuses but sigs.k8s.io/yaml reads the first node of, and a resource's string a replacement parses as structured data, are each refused before kustomize expands their aliases, in bounded heap

package kbuild

import (
	"path/filepath"
	"strings"
	"testing"
)

// trailerBomb gives back a flow list of copies aliases of an anchored string of size bytes, then trailer, a line yaml.v3 refuses and sigs.k8s.io/yaml never reads, since it decodes only the first node
// the list starts with a space, so kustomize takes it as yaml for a json patch, not json, see jsonPatchFromBytes
func trailerBomb(size, copies int, trailer string) string {
	return " [&a " + strings.Repeat("x", size) + strings.Repeat(", *a", copies) + "]\n" + trailer
}

// check that a patch, replacements, configurations or crds file whose aliases yaml.v3 cant count, since it doesnt parse, is refused naming only the file, in bounded heap, where sigs.k8s.io/yaml would expand 100 copies of a 1 MiB string
func TestBuildRefusesFileOnlyV2Parses(t *testing.T) {
	for _, c := range []struct{ name, file, field string }{
		{"patch", "p.yaml", "patches:\n- path: p.yaml\n  target:\n    kind: ConfigMap\n    name: shop\n"},
		{"patch not named like yaml", "p.txt", "patches:\n- path: p.txt\n  target:\n    kind: ConfigMap\n    name: shop\n"},
		{"replacements", "r.yaml", "replacements:\n- path: r.yaml\n"},
		{"configurations", "c.yaml", "configurations:\n- c.yaml\n"},
		{"crds", "crd.yaml", "crds:\n- crd.yaml\n"},
	} {
		// a trailer after a separator kyaml refuses, which sigs.k8s.io/yaml never reads either
		for _, trailer := range []string{": *\n", "--- : *\n"} {
			t.Run(c.name+" "+trailer, func(t *testing.T) {
				dir := writeTree(t, map[string]string{"kustomization.yaml": shopKustomization + c.field, "cm.yaml": shopConfigMap, c.file: trailerBomb(1<<20, 100, trailer)})
				var err error
				heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
				if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, c.file)+" holds yaml anchors and aliases and doesn't parse") || strings.Contains(err.Error(), "xxx") {
					t.Errorf("got %v, want a refusal naming only %s", err, c.file)
				}
				t.Logf("peak heap %d MiB", heap>>20)
				if heap > 256<<20 {
					t.Errorf("heap reached %d MiB, want under 256 MiB", heap>>20)
				}
			})
		}
	}
}

// structuredConfigMap gives back the shop's ConfigMap whose data.cfg holds json with an anchored string of size bytes named by copies aliases, and a key c a replacement sets
func structuredConfigMap(size, copies int) string {
	return shopConfigMap + "data:\n  cfg: |\n    {\"a\": &s \"" + strings.Repeat("x", size) + "\", \"b\": [" + strings.TrimSuffix(strings.Repeat("*s, ", copies), ", ") + "], \"c\": \"old\"}\n"
}

// structuredKustomization is the shop's Kustomization with a source ConfigMap and a replacement setting the shop's data.cfg.c, a field path into the json in data.cfg
const structuredKustomization = shopKustomization + "- src.yaml\nreplacements:\n- source:\n    kind: ConfigMap\n    name: src\n    fieldPath: data.tier\n  targets:\n  - select:\n      kind: ConfigMap\n      name: shop\n    fieldPaths:\n    - data.cfg.c\n"

// structuredSource is the ConfigMap the replacement copies from
const structuredSource = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: src\ndata:\n  tier: gold\n"

// check that json in a resource's string, which a replacement's structured-data field path parses and marshals back copying an anchored string per alias, counts what its aliases add, 100 copies of 1 MiB refused in bounded heap naming only the file, while a few small copies build
func TestBuildCountsStructuredReplacementTarget(t *testing.T) {
	t.Run("100 copies of 1 MiB", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"kustomization.yaml": structuredKustomization, "cm.yaml": structuredConfigMap(1<<20, 100), "src.yaml": structuredSource})
		var err error
		heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
		if err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "cm.yaml")+" holds yaml aliases that expand past") || strings.Contains(err.Error(), "xxx") {
			t.Errorf("got %v, want an alias refusal naming only cm.yaml", err)
		}
		t.Logf("peak heap %d MiB", heap>>20)
		if heap > 256<<20 {
			t.Errorf("heap reached %d MiB, want under 256 MiB", heap>>20)
		}
	})
	t.Run("3 copies", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"kustomization.yaml": structuredKustomization, "cm.yaml": structuredConfigMap(10, 3), "src.yaml": structuredSource})
		out, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
		if err != nil || len(out) != 1 || !strings.Contains(string(out[0].Output), `\"c\":\"gold\"`) && !strings.Contains(string(out[0].Output), `"c":"gold"`) {
			t.Errorf("got %v, want the shop's cfg with c set to gold", err)
			if err == nil {
				t.Logf("%s", out[0].Output)
			}
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
