// tests that the alias check counts only the files kustomize reads, so a file in the tree it never reads cant refuse a build

package kbuild

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/collect"
)

// writeTree writes files under a new directory, by their paths in it
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// shopKustomization lists cm.yaml, the shop's one resource
const shopKustomization = "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n- cm.yaml\n"

// shopConfigMap is the shop's one resource
const shopConfigMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop\n"

// check that a README holding Go code with & and * in the tree builds, since kustomize never reads it
func TestBuildSkipsReadme(t *testing.T) {
	readme := "# Shop\n\nConfigure it in Go:\n\n```go\ncfg := &Config{Replicas: 2}\nvar c *Config = cfg\n```\n"
	dir := writeTree(t, map[string]string{"kustomization.yaml": shopKustomization, "cm.yaml": shopConfigMap, "README.md": readme})
	if _, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}); err != nil {
		t.Errorf("got %v, want the build to pass", err)
	}
}

// check that a file not named like yaml is still checked when kustomize reads it, refused naming its path in the directory read
func TestBuildChecksFilesItReads(t *testing.T) {
	var b strings.Builder
	b.WriteString(shopConfigMap + "data:\n  l0: &l0 [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n")
	// each level a list of 9 aliases of the one before, 9^10 nodes once expanded
	for i := 1; i <= 10; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&b, "  l%d: &l%d [%s]\n", i, i, strings.Repeat(p+", ", 8)+p)
	}
	dir := writeTree(t, map[string]string{"kustomization.yaml": strings.Replace(shopKustomization, "cm.yaml", "cm.txt", 1), "cm.txt": b.String()})
	_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	var kerr *collect.KustomizeError
	if !errors.As(err, &kerr) || kerr.Reason != collect.AliasFileReason(filepath.Join(dir, "cm.txt")) {
		t.Errorf("got %v, want a refusal naming cm.txt", err)
	}
}

// check that a generator's data files, which kustomize never parses as yaml, build even when they hold & and * and dont parse as yaml
func TestBuildGeneratorDataFiles(t *testing.T) {
	for name, body := range map[string]string{
		"main.c":    "#include <stdio.h>\nint main(void) {\n  int x = 1;\n  int *p = &x;\n  return *p;\n}\n",
		"README.md": "# Shop\n\nConfigure it in Go:\n\n```go\ncfg := &Config{Replicas: 2}\nvar c *Config = cfg\n```\n",
		"tmpl.yaml": "base: &base\n  replicas: 2\nweb:\n  <<: *base\n  image: {{ .Values.image }}\n\tbad: tab\n",
		"run.sh":    "#!/bin/sh\nset -e\nshop: web &job\nwait *job\n",
	} {
		t.Run(name, func(t *testing.T) {
			k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nconfigMapGenerator:\n- name: shop\n  files:\n  - " + name + "\n"
			dir := writeTree(t, map[string]string{"kustomization.yaml": k, name: body})
			if _, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")}); err != nil {
				t.Errorf("got %v, want the build to pass", err)
			}
		})
	}
}

// inlineBomb gives back a ConfigMap named name with 5 levels of nested aliases, about 672,000 nodes once expanded, every line indented by indent
func inlineBomb(name, indent string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%sapiVersion: v1\n%skind: ConfigMap\n%smetadata:\n%s  name: %s\n%sdata:\n%s  l0: &l0 [lol, lol, lol, lol, lol, lol, lol, lol, lol]\n", indent, indent, indent, indent, name, indent, indent)
	for i := 1; i <= 5; i++ {
		p := fmt.Sprintf("*l%d", i-1)
		fmt.Fprintf(&b, "%s  l%d: &l%d [%s]\n", indent, i, i, strings.Repeat(p+", ", 8)+p)
	}
	return b.String()
}

// check that inline patches each under the budget count against the build's budget, so one patch builds and 16 are refused naming only the path
func TestBuildCountsInlinePatches(t *testing.T) {
	for _, tc := range []struct {
		n       int
		refused bool
	}{
		{1, false},
		{16, true},
	} {
		t.Run(fmt.Sprint(tc.n), func(t *testing.T) {
			var k strings.Builder
			k.WriteString("apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n")
			files := map[string]string{}
			for i := range tc.n {
				fmt.Fprintf(&k, "- cm%d.yaml\n", i)
				files[fmt.Sprintf("cm%d.yaml", i)] = fmt.Sprintf("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: shop%d\n", i)
			}
			k.WriteString("patches:\n")
			for i := range tc.n {
				k.WriteString("- patch: |\n" + inlineBomb(fmt.Sprintf("shop%d", i), "    "))
			}
			files["kustomization.yaml"] = k.String()
			dir := writeTree(t, files)
			_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			if !tc.refused {
				if err != nil {
					t.Errorf("got %v, want the build to pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), collect.BuildAliasReason+", once it reads "+filepath.Join(dir, "kustomization.yaml")) || strings.Contains(err.Error(), "lol") {
				t.Errorf("got %v, want a build alias refusal naming only kustomization.yaml", err)
			}
		})
	}
}

// check that the patches in a plugin config file count together, past the build's budget between them, refused naming only the file
func TestBuildCountsPluginConfigPatches(t *testing.T) {
	var cfg strings.Builder
	for i := range 16 {
		fmt.Fprintf(&cfg, "apiVersion: builtin\nkind: PatchTransformer\nmetadata:\n  name: p%d\npatch: |\n%s---\n", i, inlineBomb(fmt.Sprintf("shop%d", i), "  "))
	}
	dir := writeTree(t, map[string]string{"kustomization.yaml": shopKustomization + "transformers:\n- t.yaml\n", "cm.yaml": shopConfigMap, "t.yaml": cfg.String()})
	_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	if err == nil || !strings.Contains(err.Error(), "its transformers name t.yaml, a plugin config whose yaml aliases expand past") || strings.Contains(err.Error(), "lol") {
		t.Errorf("got %v, want an alias refusal naming only t.yaml", err)
	}
}

// listPatches gives back an inline List of m PatchTransformers, the first anchoring a patch whose aliases add about 900,000 nodes, the rest naming it by alias
func listPatches(m int) string {
	var b strings.Builder
	b.WriteString("  apiVersion: v1\n  kind: List\n  items:\n")
	for i := range m {
		fmt.Fprintf(&b, "  - apiVersion: builtin\n    kind: PatchTransformer\n    metadata:\n      name: p%d\n    target:\n      kind: Deployment\n      name: shop\n", i)
		if i > 0 {
			b.WriteString("    patch: *bp\n")
			continue
		}
		b.WriteString("    patch: &bp |\n      apiVersion: apps/v1\n      kind: Deployment\n      metadata:\n        name: shop\n      spec:\n        l0: &l0 [a,a,a,a,a,a,a,a,a,a]\n")
		for j := 1; j <= 4; j++ {
			p := fmt.Sprintf("*l%d", j-1)
			fmt.Fprintf(&b, "        l%d: &l%d [%s]\n", j, j, strings.Repeat(p+",", 9)+p)
		}
		b.WriteString("        l5: [" + strings.Repeat("*l4,", 6) + "*l4]\n")
	}
	return b.String()
}

// check that a patch string named by many aliases counts once for each, since kustomize parses it once for each, so one builds and 96 are refused naming only the path
func TestBuildCountsAliasedPatches(t *testing.T) {
	deployment := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: shop\nspec:\n  replicas: 1\n"
	for _, tc := range []struct {
		m       int
		refused bool
	}{
		{1, false},
		{96, true},
	} {
		t.Run(fmt.Sprint(tc.m), func(t *testing.T) {
			k := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nresources:\n- d.yaml\ntransformers:\n- |\n" + listPatches(tc.m)
			dir := writeTree(t, map[string]string{"kustomization.yaml": k, "d.yaml": deployment})
			_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			if !tc.refused {
				if err != nil {
					t.Errorf("got %v, want the build to pass", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), dir+" is a Kustomize directory the read won't build (its transformers field holds a string whose yaml aliases expand past") || strings.Contains(err.Error(), "l4") {
				t.Errorf("got %v, want an alias refusal naming only the directory", err)
			}
		})
	}
}

// check that a generator's data file holding aliases past the budget builds, since kustomize copies its bytes without parsing them, and that the same file named as a resource too is still refused
func TestBuildGeneratorDataOverBudget(t *testing.T) {
	var b strings.Builder
	b.WriteString("l0: &l0 [a,a,a,a,a,a,a,a,a,a]\n")
	for j := 1; j <= 6; j++ {
		p := fmt.Sprintf("*l%d", j-1)
		fmt.Fprintf(&b, "l%d: &l%d [%s]\n", j, j, strings.Repeat(p+",", 9)+p)
	}
	gen := "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nconfigMapGenerator:\n- name: shop\n  files:\n  - big.yaml\n"
	for _, tc := range []struct {
		name, kustomization string
		refused             bool
	}{
		{"files", gen, false},
		{"key=path", strings.Replace(gen, "- big.yaml", "- data=big.yaml", 1), false},
		{"envs", "apiVersion: kustomize.config.k8s.io/v1beta1\nkind: Kustomization\nsecretGenerator:\n- name: shop\n  envs:\n  - big.yaml\n", false},
		{"a resource too", gen + "resources:\n- big.yaml\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeTree(t, map[string]string{"kustomization.yaml": tc.kustomization, "big.yaml": b.String()})
			_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			var kerr *collect.KustomizeError
			switch {
			case tc.refused && (!errors.As(err, &kerr) || kerr.Reason != collect.AliasFileReason(filepath.Join(dir, "big.yaml"))):
				t.Errorf("got %v, want a refusal naming big.yaml", err)
			case !tc.refused && err != nil && !strings.Contains(err.Error(), "kustomize can't build it"):
				t.Errorf("got %v, want no alias refusal", err)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
