// tests that a directory read leaves out what isnt a plain file or directory, a pipe stands in for a Windows junction, which is neither a link nor a directory

//go:build unix

package collect

import (
	"path/filepath"
	"syscall"
	"testing"
)

// check that a pipe named like a manifest isnt listed, reading one would block
func TestManifestPathsLeavesOutNonPlainFiles(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "shop.yaml"), 0o600); err != nil {
		t.Fatal(err)
	}
	// invoking manifestPaths, its defined in files.go
	paths, builds, err := FileSource{Dir: dir}.manifestPaths()
	if err != nil || len(paths) != 0 || len(builds) != 0 {
		t.Fatalf("got paths %v, builds %v and error %v, want none", paths, builds, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
