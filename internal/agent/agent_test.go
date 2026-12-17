// tests the agent's capture, seal, sign, buffer and send path end to end against a directory of acme/shop manifests

package agent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// shopManifests are the acme/shop objects the tests capture
const shopManifests = `apiVersion: v1
kind: Namespace
metadata: {name: shop}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: web, namespace: shop}
data: {color: teal}
`

// fakeDest records what it was sent and answers with outcome
type fakeDest struct {
	outcome Outcome
	err     error
	got     []Entry
}

func (f *fakeDest) Name() string { return "fake" }

func (f *fakeDest) Send(_ context.Context, e Entry) (Outcome, error) {
	f.got = append(f.got, e)
	return f.outcome, f.err
}

// newTestAgent takes a destination and gives back an agent reading a directory of acme/shop manifests, with the directory
func newTestAgent(t *testing.T, dest Destination) (*Agent, string) {
	t.Helper()
	in := t.TempDir()
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(shopManifests), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := &Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	a := &Agent{
		Capturer: &Capturer{Collector: collect.FileSource{Dir: in}, ClusterName: "acme", Version: "v0.5.0-test"},
		Store:    &MemoryStore{}, Buffer: buf, Dest: dest, Settle: time.Minute, Interval: 15 * time.Minute,
		Version: "v0.5.0-test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := a.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, in
}

// check that two snapshots to a directory are signed, chained and read back, and an unchanged cluster after a watch event sends nothing
func TestAgentDirChain(t *testing.T) {
	out := t.TempDir()
	a, in := newTestAgent(t, DirDestination{Dir: out})
	ctx := context.Background()
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	// a watch event with nothing changed is skipped
	a.Snapshot(ctx, false)
	if n, _, _ := a.Buffer.Stats(); n != 0 {
		t.Fatalf("an unchanged snapshot was buffered")
	}
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(shopManifests[:len(shopManifests)-6]+"green}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Snapshot(ctx, false)
	a.Drain(ctx)
	files, _ := filepath.Glob(filepath.Join(out, "*.pb.zst"))
	if len(files) != 2 {
		t.Fatalf("%d snapshot files, want 2", len(files))
	}
	var prevHash string
	for i, f := range files {
		raw, _ := os.ReadFile(f)
		sigFile, err := os.ReadFile(f + ".sig")
		if err != nil {
			t.Fatal(err)
		}
		sig, _ := snapshot.ParseSig(sigFile)
		body, err := snapshot.Decompress(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := sig.Verify(body); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		s, err := snapshot.Unmarshal(body)
		if err != nil {
			t.Fatal(err)
		}
		// the files are named by UUIDv7, so they sort in capture order
		if s.GetSequence() != uint64(i+1) || s.GetPreviousSnapshotSha256() != prevHash || s.GetSchemaVersion() != snapshot.SchemaVersionV1alpha2 {
			t.Fatalf("snapshot %d: sequence %d, previous %q, want previous %q", i, s.GetSequence(), s.GetPreviousSnapshotSha256(), prevHash)
		}
		if s.GetProducer().GetName() != ProducerName || filepath.Base(f) != s.GetId()+".pb.zst" {
			t.Fatalf("producer %v, file %s, id %s", s.GetProducer(), f, s.GetId())
		}
		prevHash = snapshot.SHA256(body)
	}
	if h := a.Health(); h.BufferSnapshots != 0 || h.LastSendAt == "" || h.LastSnapshotAt == "" {
		t.Fatalf("health %+v", h)
	}
}

// check that a destination asking to retry keeps the snapshot buffered and backs off, and one refusing for good drops it and counts it
func TestAgentRetryAndDrop(t *testing.T) {
	d := &fakeDest{outcome: Retry, err: errors.New("ingest down")}
	a, _ := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Unix(1765900000, 0)
	a.Now = func() time.Time { return now }
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	a.Drain(ctx) // within the backoff, so not tried again
	if len(d.got) != 1 {
		t.Fatalf("sent %d times, want 1 inside the backoff", len(d.got))
	}
	if h := a.Health(); h.BufferSnapshots != 1 || h.LastError == "" {
		t.Fatalf("health %+v", h)
	}
	now = now.Add(time.Minute)
	d.outcome, d.err = Drop, errors.New("413")
	a.Drain(ctx)
	if h := a.Health(); h.BufferSnapshots != 0 || h.DroppedSnapshots != 1 {
		t.Fatalf("health after drop %+v", h)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
