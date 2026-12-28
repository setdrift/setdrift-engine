// tests that a generator's literals and data files are counted as a replacement parses them, and that a large json file with escapes costs a scan to check

package kbuild

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// bombJSON gives back json with a string of size bytes anchored and named by copies aliases, size times copies bytes once a replacement parses and marshals it
func bombJSON(size, copies int) string {
	return `{"k":"a","d":&a "` + strings.Repeat("x", size) + `","l":[` + strings.TrimSuffix(strings.Repeat("*a,", copies), ",") + "]}"
}

// lineBomb gives back flow yaml on one line with levels of nested aliases, 9 to the power of levels nodes once expanded, short enough for an env file's line, which yaml.v3's own check refuses to expand, but the read counts it as it counts a resource's string
func lineBomb(levels int) string {
	var b strings.Builder
	b.WriteString(`{"k":"a","l0":&l0 [s,s,s,s,s,s,s,s,s]`)
	for i := 1; i <= levels; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&b, `,"l%d":&l%d [%s]`, i, i, strings.TrimSuffix(strings.Repeat(p+",", 9), ","))
	}
	b.WriteString("}")
	return b.String()
}

// genReplacement ends a Kustomization whose replacement writes into data.cfg.k of the gen ConfigMap, a path that runs into the cfg string, so kustomize parses it as structured data
const genReplacement = `- name: src
  literals:
  - v=2
generatorOptions:
  disableNameSuffixHash: true
replacements:
- source:
    kind: ConfigMap
    name: src
    fieldPath: data.v
  targets:
  - select:
      kind: ConfigMap
      name: gen
    fieldPaths:
    - data.cfg.k
`

// check that a generator's literal, files entry and env file holding aliases a replacement would expand past the budget, to gigabytes for the literal and files, are refused, in bounded heap, naming the field or file and no content
func TestBuildGeneratorDataReplacement(t *testing.T) {
	big := bombJSON(512<<10, 1000)
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"literal", map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  literals:\n  - cfg=" + big + "\n" + genReplacement}, "its configMapGenerator field holds a string whose yaml aliases expand past"},
		{"quoted literal", map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  literals:\n  - cfg='" + big + "'\n" + genReplacement}, "its configMapGenerator field holds a string whose yaml aliases expand past"},
		{"txt file", map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  files:\n  - cfg=bomb.txt\n" + genReplacement, "bomb.txt": big + "\n"}, "bomb.txt holds yaml aliases that expand past"},
		{"yaml file", map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  files:\n  - cfg=bomb.yaml\n" + genReplacement, "bomb.yaml": big + "\n"}, "bomb.yaml holds yaml aliases that expand past"},
		{"env file, nodes", map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  envs:\n  - cfg.env\n" + genReplacement, "cfg.env": "cfg=" + lineBomb(7) + "\n"}, "cfg.env holds yaml aliases that expand past"},
		{"env file", map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  envs:\n  - cfg.env\n" + genReplacement, "cfg.env": "# shop\ncfg=" + bombJSON(60<<10, 1200) + "\n"}, "cfg.env holds yaml aliases that expand past"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, tc.files)
			var err error
			heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "xxx") {
				t.Errorf("got %v, want %q", err, tc.want)
			}
			t.Logf("peak heap %d MiB", heap>>20)
			if heap > 256<<20 {
				t.Errorf("heap reached %d MiB, want under 256 MiB", heap>>20)
			}
		})
	}
}

// check that a generator's plain data, json, a script holding & and *, and a template that doesnt parse, builds with a replacement writing into it, and that data past the budget still builds when no replacement can parse it
func TestBuildGeneratorDataPlain(t *testing.T) {
	for _, tc := range []struct {
		name, gen, file, body, want string
	}{
		{"json literal", "  literals:\n  - cfg={\"k\":\"a\",\"tier\":\"gold\"}\n", "", "", `{"k":"2","tier":"gold"}`},
		{"json file", "  files:\n  - cfg=cfg.json\n", "cfg.json", "{\"k\": \"a\", \"tier\": \"gold\"}\n", `{"k":"2","tier":"gold"}`},
		{"script", "  files:\n  - cfg=run.sh\n", "run.sh", "#!/bin/sh\nshop: web &job\nwait *job\n", "wait *job"},
		{"template", "  files:\n  - cfg=tmpl.yaml\n", "tmpl.yaml", "base: &base\n  replicas: 2\nweb:\n  <<: *base\n  image: {{ .Values.image }}\n\tbad: tab\n", "bad: tab"},
		{"env", "  envs:\n  - cfg.env\n", "cfg.env", "cfg={\"k\":\"a\"}\nrun=a && b *\n", `{"k":"2"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n" + tc.gen + genReplacement}
			if tc.file != "" {
				files[tc.file] = tc.body
			}
			dir := writeTree(t, files)
			out, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			// a replacement into a string that doesnt parse as structured data fails in kustomize, which is kustomize's own refusal, not the read's
			if err != nil && !strings.Contains(err.Error(), "kustomize can't build it") {
				t.Fatalf("got %v, want no alias refusal", err)
			}
			if err == nil && (len(out) != 1 || !strings.Contains(string(out[0].Output), tc.want)) {
				t.Errorf("got %v, want the ConfigMap holding %q:\n%s", err, tc.want, out[0].Output)
			}
		})
	}
	t.Run("over budget, no replacement", func(t *testing.T) {
		dir := writeTree(t, map[string]string{"kustomization.yaml": kustomizationHead + "configMapGenerator:\n- name: gen\n  files:\n  - cfg=bomb.txt\n", "bomb.txt": bombJSON(1<<10, 100_000) + "\n"})
		if _, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}); err != nil {
			t.Errorf("got %v, want the build to pass", err)
		}
	})
}

// check that a 15 MiB json file holding an escaped quote but no & or *, which cant hide an alias, is checked in a scan, under 200 MiB of heap, rather than parsed for its strings
func TestBuildJSONEscapeCost(t *testing.T) {
	data := "[" + strings.Repeat("0,", 7_500_000) + "\"\\\"\"]\n"
	dir := writeTree(t, map[string]string{"kustomization.yaml": kustomizationHead + "resources:\n- cm.yaml\n", "cm.yaml": copiedTarget, "shop.json": data})
	var err error
	heap := peakHeap(func() { _, err = Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}) })
	if err != nil {
		t.Fatalf("got %v, want the build to pass", err)
	}
	t.Logf("file %d MiB, peak heap %d MiB", len(data)>>20, heap>>20)
	if heap > 200<<20 {
		t.Errorf("heap reached %d MiB, want under 200 MiB", heap>>20)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
