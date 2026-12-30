// tests the budget on the in-memory copy, so a tree of build artifacts beside a Kustomization cant grow a build to gigabytes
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

// treeDir writes a Kustomization and n files of size bytes each, sparse so writing them costs nothing, and gives back the directory
func treeDir(t *testing.T, n int, size int64) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kustomization.yaml"), []byte("namePrefix: shop-\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "build"), 0o755); err != nil {
		t.Fatal(err)
	}
	// writing each file, truncated up to its size so it takes no space
	for i := range n {
		path := filepath.Join(dir, "build", fmt.Sprintf("shop-%05d.tar", i))
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		// checking if it has a size, if so its truncated up to it
		if size > 0 {
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
		}
	}
	return dir
}

// check that a tree whose files add up past the copy's budget, in bytes or in files, is refused with a KustomizeError naming the directory, before kustomize runs
func TestBuildTreeOverBudget(t *testing.T) {
	// building each tree in its own subtest
	for _, tc := range []struct {
		name string
		n    int
		size int64
	}{
		{"bytes", 5, 60 << 20},
		{"files", maxTreeFiles + 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := treeDir(t, tc.n, tc.size)
			// invoking Build, its defined in kbuild.go
			_, err := Build(dir, []string{filepath.Join(dir, "kustomization.yaml")})
			var kerr *collect.KustomizeError
			if !errors.As(err, &kerr) || kerr.Dir != dir || !strings.Contains(err.Error(), "more than the read copies") {
				t.Errorf("got %v, want a KustomizeError naming %s", err, dir)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
