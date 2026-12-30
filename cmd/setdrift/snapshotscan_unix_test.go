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

// check that a device or pipe is refused before its opened, by its look alone, not by its open handle after
// opening a device can do something of its own, like a tape rewinding, so the look before opening is what keeps it shut
func TestReadCappedNeverOpensSpecial(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	var opened []string
	old := openScanned
	t.Cleanup(func() { openScanned = old })
	openScanned = func(p string, flag int, perm os.FileMode) (*os.File, error) {
		opened = append(opened, p)
		return old(p, flag, perm)
	}
	for _, p := range []string{"/dev/null", "/dev/zero", fifo} {
		if _, err := os.Lstat(p); err != nil {
			continue
		}
		if _, why, err := readCapped(p, textCap); err != nil || why != specialFile {
			t.Errorf("%s: got %q %v, want %q", p, why, err, specialFile)
		}
	}
	if len(opened) > 0 {
		t.Errorf("opened %q before refusing it", opened)
	}
	// a regular file is still opened, so the swap is whats called
	f := filepath.Join(t.TempDir(), "cm.yaml")
	if err := os.WriteFile(f, []byte("kind: ConfigMap\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readCapped(f, textCap); err != nil || len(opened) != 1 {
		t.Errorf("regular file: %v, opened %q", err, opened)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
