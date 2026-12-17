// tests the ingest destination against a fake ingest, enrollment, mutual TLS sends, renewal, key rotation and each answer ingest can give

package agent

import (
	"context"
	"crypto/x509"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/agent/agenttest"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// newIngestAgent takes a fake ingest and a token and gives back an agent sending to it, reading acme/shop manifests
func newIngestAgent(t *testing.T, fake *agenttest.Ingest, token string) (*Agent, *Ingest) {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	store := &MemoryStore{}
	buf := &Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	in := &Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: store, Version: "v0.5.0-test", Log: log,
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil },
		Buffered:    func() int { n, _, _ := buf.Stats(); return n }}
	a, _ := newTestAgent(t, in)
	a.Store, a.Buffer = store, buf
	if err := a.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, in
}

// check enrollment, a signed send with the protocol's headers, health, renewal past half the certificate's life, and key rotation
func TestIngestEnrollSendRenewRotate(t *testing.T) {
	ctx := context.Background()
	fake := agenttest.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	if !in.Ready() || fake.Enrolls != 1 {
		t.Fatalf("not enrolled: ready %v, enrolls %d, last error %q", in.Ready(), fake.Enrolls, a.Health().LastError)
	}
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	a.reportHealth(ctx)
	fake.Mu.Lock()
	if len(fake.Snapshots) != 1 || len(fake.Health) != 1 {
		t.Fatalf("ingest got %d snapshots, %d health reports", len(fake.Snapshots), len(fake.Health))
	}
	got := fake.Snapshots[0]
	if got.ContentType != ContentType || got.Encoding != "zstd" {
		t.Fatalf("headers %+v", got)
	}
	s, err := snapshot.Unmarshal(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	if s.GetId() != got.ID || s.GetClusterId() != "cl-acme" || s.GetOrgId() != "org-acme" || s.GetSequence() != 1 {
		t.Fatalf("snapshot id %s header %s cluster %s org %s seq %d", s.GetId(), got.ID, s.GetClusterId(), s.GetOrgId(), s.GetSequence())
	}
	if n, ok := fake.Health[0]["buffer_snapshots"].(float64); !ok || n != 0 {
		t.Fatalf("health %v", fake.Health[0])
	}
	fake.Mu.Unlock()

	// before half the certificate's life nothing happens, after it a renewal
	in.Now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	if err := in.Prepare(ctx, a.state); err != nil || fake.Renewals != 0 {
		t.Fatalf("renewed early: %v, %d", err, fake.Renewals)
	}
	in.Now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	if err := in.Prepare(ctx, a.state); err != nil || fake.Renewals != 1 {
		t.Fatalf("renewal: %v, %d", err, fake.Renewals)
	}

	// a key older than RotateAfter is replaced, and the next snapshot is signed by the new one, which ingest checks against the new certificate
	old := a.state.Key
	in.RotateAfter = time.Hour
	in.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err := in.Prepare(ctx, a.state); err != nil {
		t.Fatal(err)
	}
	if a.state.Key.Equal(old) || fake.Renewals != 2 {
		t.Fatalf("key not rotated: renewals %d", fake.Renewals)
	}
	saved, _ := a.Store.Load(ctx, time.Now())
	if !saved.Key.Equal(a.state.Key) {
		t.Fatal("the rotated key was not saved")
	}
	in.Now = time.Now
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if len(fake.Snapshots) != 2 {
		t.Fatalf("after rotation ingest has %d snapshots, last error %q", len(fake.Snapshots), a.lastErr)
	}
	s2, _ := snapshot.Unmarshal(fake.Snapshots[1].Body)
	if s2.GetSequence() != 2 || s2.GetPreviousSnapshotSha256() != snapshot.SHA256(got.Body) {
		t.Fatalf("chain broken across rotation: seq %d", s2.GetSequence())
	}
}

// check that a short certificate backdated by the CA, 6 minutes with NotBefore 5 minutes back, renews after half its real life and not at every check
func TestIngestRenewsBackdatedCertAtHalfLife(t *testing.T) {
	ctx := context.Background()
	fake := agenttest.New(t, "acme-token", 6*time.Minute)
	a, in := newIngestAgent(t, fake, "acme-token")
	start := time.Now()
	for _, c := range []struct {
		after    time.Duration
		renewals int
	}{{time.Minute, 0}, {2 * time.Minute, 0}, {3*time.Minute + 30*time.Second, 1}} {
		in.Now = func() time.Time { return start.Add(c.after) }
		if err := in.Prepare(ctx, a.state); err != nil {
			t.Fatal(err)
		}
		if fake.Renewals != c.renewals {
			t.Fatalf("after %v: %d renewals, want %d", c.after, fake.Renewals, c.renewals)
		}
	}
}

// check each answer ingest can give, 409 keeps buffering, 202 counts as delivered, 400 drops, 403 asks for a renewal
func TestIngestAnswers(t *testing.T) {
	ctx := context.Background()
	fake := agenttest.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	a.Snapshot(ctx, true)
	e, _, _ := a.Buffer.Oldest()
	for _, c := range []struct {
		status int
		want   Outcome
	}{{http.StatusConflict, Retry}, {http.StatusAccepted, Delivered}, {http.StatusBadRequest, Drop}, {http.StatusRequestEntityTooLarge, Drop},
		{http.StatusForbidden, Retry}, {http.StatusServiceUnavailable, Retry}, {http.StatusOK, Delivered}} {
		fake.Mu.Lock()
		fake.Status = c.status
		fake.Mu.Unlock()
		if got, _ := in.Send(ctx, e); got != c.want {
			t.Errorf("%d: outcome %v, want %v", c.status, got, c.want)
		}
	}
	if !in.renewNow {
		t.Error("a 403 did not ask for a renewal")
	}
}

// check that a refused token leaves the agent waiting, taking no snapshot that couldnt name its cluster
func TestIngestBadToken(t *testing.T) {
	fake := agenttest.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "not-the-token")
	if in.Ready() || a.Health().LastError == "" {
		t.Fatalf("ready %v with a bad token", in.Ready())
	}
	a.Snapshot(context.Background(), true)
	if n, _, _ := a.Buffer.Stats(); n != 0 {
		t.Fatal("a snapshot was taken before enrollment")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
