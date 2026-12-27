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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
