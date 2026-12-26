// tests the buffer's bounds, size and age with the oldest dropped first, and that it survives a restart

package uplink

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// entry takes a sequence number, a capture time and a size and gives back an entry of that many bytes
func entry(seq uint64, at time.Time, size int) Entry {
	return Entry{ID: fmt.Sprintf("id-%d", seq), Sequence: seq, CapturedAt: at, Body: bytes.Repeat([]byte{byte(seq)}, size)}
}

// check that the buffer drops the oldest entries past its size and counts them
func TestBufferMaxBytes(t *testing.T) {
	t0 := time.Unix(1765900000, 0)
	b := &Buffer{Dir: t.TempDir(), MaxBytes: 250}
	if err := b.Open(); err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 5; i++ {
		if err := b.Add(entry(i, t0.Add(time.Duration(i)*time.Minute), 100), t0.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	n, size, dropped := b.Stats()
	if n != 2 || size != 200 || dropped != 3 {
		t.Fatalf("got %d entries, %d bytes, %d dropped; want 2, 200, 3", n, size, dropped)
	}
	e, ok, err := b.Oldest()
	if err != nil || !ok || e.Sequence != 4 || len(e.Body) != 100 {
		t.Fatalf("oldest: %v %v seq %d", ok, err, e.Sequence)
	}
}

// check that entries older than the max age are dropped, and only those
func TestBufferMaxAge(t *testing.T) {
	t0 := time.Unix(1765900000, 0)
	b := &Buffer{Dir: t.TempDir(), MaxAge: 24 * time.Hour}
	if err := b.Open(); err != nil {
		t.Fatal(err)
	}
	for i := uint64(0); i < 3; i++ {
		if err := b.Add(entry(i+1, t0.Add(time.Duration(i)*12*time.Hour), 10), t0.Add(time.Duration(i)*12*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	// 25 hours after the first, it alone is past 24 hours
	b.Trim(t0.Add(25 * time.Hour))
	if n, _, dropped := b.Stats(); n != 2 || dropped != 1 {
		t.Fatalf("got %d entries, %d dropped; want 2, 1", n, dropped)
	}
}

// check that a reopened buffer has the same entries in order, and a write cut short is cleaned up
func TestBufferSurvivesRestart(t *testing.T) {
	t0 := time.Unix(1765900000, 0)
	dir := t.TempDir()
	b := &Buffer{Dir: dir}
	if err := b.Open(); err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 3; i++ {
		if err := b.Add(entry(i, t0.Add(time.Duration(i)*time.Minute), 10), t0); err != nil {
			t.Fatal(err)
		}
	}
	b.Done("id-1")
	// a body without metadata and a temporary file, as a crash mid-write leaves
	_ = os.WriteFile(filepath.Join(dir, "00000000000000000009-orphan.pb.zst"), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "x.json.tmp"), []byte("x"), 0o600)
	b2 := &Buffer{Dir: dir}
	if err := b2.Open(); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := b2.Stats(); n != 2 {
		t.Fatalf("reopened with %d entries, want 2", n)
	}
	if e, _, _ := b2.Oldest(); e.Sequence != 2 {
		t.Fatalf("oldest after restart is %d, want 2", e.Sequence)
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 4 {
		t.Fatalf("%d files left, want the 4 of two entries", len(files))
	}
}

// check that each drop is logged with its reason, and one snapshot bigger than the whole buffer says so
func TestBufferLogsDrops(t *testing.T) {
	t0 := time.Unix(1765900000, 0)
	var logs bytes.Buffer
	b := &Buffer{Dir: t.TempDir(), MaxBytes: 50, MaxAge: time.Hour, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	if err := b.Open(); err != nil {
		t.Fatal(err)
	}
	if err := b.Add(entry(1, t0, 100), t0); err != nil {
		t.Fatal(err)
	}
	if err := b.Add(entry(2, t0, 10), t0); err != nil {
		t.Fatal(err)
	}
	b.Trim(t0.Add(2 * time.Hour))
	for _, want := range []string{"sequence=1 reason=\"it alone is bigger than --buffer-max-size", "sequence=2 reason=\"it was older than --buffer-max-age"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("no log with %q:\n%s", want, logs.String())
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
