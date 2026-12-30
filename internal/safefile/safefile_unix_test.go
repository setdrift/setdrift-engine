//go:build unix

// tests that the probe WriteFile opens a file with refuses a link and doesnt block on a FIFO

package safefile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// check that the probe's flags refuse a link and dont block on a FIFO, either swapped in after WriteFile checks the path
func TestProbeFlags(t *testing.T) {
	skipWindows(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	// checking if opening the link fails
	if f, err := os.OpenFile(link, os.O_WRONLY|probeFlags, 0); err == nil {
		_ = f.Close()
		t.Error("the probe opened a link")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	// opening the FIFO with no reader, without the flags it would wait for one
	go func() {
		f, err := os.OpenFile(fifo, os.O_WRONLY|probeFlags, 0)
		if err == nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the probe blocked on a FIFO")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
