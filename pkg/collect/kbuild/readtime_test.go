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
	var aerr *collect.AliasError
	if !errors.As(err, &aerr) || aerr.Path != filepath.Join(dir, "cm.txt") {
		t.Errorf("got %v, want an AliasError naming cm.txt", err)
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
			if err == nil || !strings.Contains(err.Error(), collect.BuildAliasReason+" once it reads "+filepath.Join(dir, "kustomization.yaml")) || strings.Contains(err.Error(), "lol") {
				t.Errorf("got %v, want a build alias refusal naming only kustomization.yaml", err)
			}
		})
	}
}

// check that the patches in a plugin config file count against the build's budget too, refused naming only the file
func TestBuildCountsPluginConfigPatches(t *testing.T) {
	var cfg strings.Builder
	for i := range 16 {
		fmt.Fprintf(&cfg, "apiVersion: builtin\nkind: PatchTransformer\nmetadata:\n  name: p%d\npatch: |\n%s---\n", i, inlineBomb(fmt.Sprintf("shop%d", i), "  "))
	}
	dir := writeTree(t, map[string]string{"kustomization.yaml": shopKustomization + "transformers:\n- t.yaml\n", "cm.yaml": shopConfigMap, "t.yaml": cfg.String()})
	_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
	if err == nil || !strings.Contains(err.Error(), collect.BuildAliasReason+" once it reads "+filepath.Join(dir, "t.yaml")) || strings.Contains(err.Error(), "lol") {
		t.Errorf("got %v, want a build alias refusal naming only t.yaml", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
