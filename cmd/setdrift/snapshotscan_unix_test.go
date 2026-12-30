//go:build unix

// tests that snapshot scan never waits on a pipe it's linked to

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// check that a link swapped to a pipe with no writer after the walk looked is refused as a special file at once, not waited on
func TestScanFileLinkToFIFO(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	link := filepath.Join(dir, "values.yaml")
	if err := os.Symlink(fifo, link); err != nil {
		t.Fatal(err)
	}
	type result struct {
		why string
		err error
	}
	done := make(chan result, 1)
	go func() {
		// invoking scanFile directly, as the walk would after its look at a regular file, its defined in snapshotscan.go
		why, _, err := scanFile(&scanOut{}, link)
		done <- result{why, err}
	}()
	select {
	case r := <-done:
		if r.err != nil || r.why != specialFile {
			t.Errorf("got %q %v, want %q", r.why, r.err, specialFile)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("scanFile blocked on the pipe")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
