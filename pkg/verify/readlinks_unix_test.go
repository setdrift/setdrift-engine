// tests that verify refuses what isnt a plain file or directory in an export, a pipe stands in for a Windows junction, which is neither a link nor a directory

//go:build unix

package verify

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// check that each of verify's walks of an export refuses a pipe
func TestWalksRefuseNonPlainFiles(t *testing.T) {
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	// each walk by name, all defined in dryrun.go
	walks := map[string]func() error{
		"localOnly":     func() error { return localOnly(root) },
		"sealedCopy":    func() error { _, err := sealedCopy(root); return err },
		"countRedacted": func() error { _, err := countRedacted(root); return err },
	}
	// going through each walk
	for name, walk := range walks {
		if err := walk(); err == nil || !strings.Contains(err.Error(), "isn't a regular file") {
			t.Errorf("%s: got %v, want the pipe refused", name, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
