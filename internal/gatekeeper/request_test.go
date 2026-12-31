// tests how ingest's request for a snapshot reaches the collector: ingest asks in its answer to the gatekeeper's health report, the collector asks the gatekeeper

package gatekeeper

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"

	"setdrift.io/setdrift-engine/internal/agent"
	"setdrift.io/setdrift-engine/pkg/agentconformance"
)

// collector gives back the collector's client for the rig's gatekeeper, with the collector's token
func (r *rig) collector() *agent.Gate {
	r.t.Helper()
	tokenFile := filepath.Join(r.dir, "collector-token")
	if err := os.WriteFile(tokenFile, []byte(collectorToken(r.t)+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return &agent.Gate{Address: strings.TrimPrefix(r.server.URL, "http://"), TokenFile: tokenFile, Log: slog.New(slog.DiscardHandler)}
}

// asked gives back the collector's answer to "did ingest ask for a snapshot"
func asked(t *testing.T, c *agent.Gate) bool {
	t.Helper()
	want, err := c.SnapshotRequested(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return want
}

// check a request from ingest reaches the collector once, and the gatekeeper says it takes requests
func TestPassesSnapshotRequest(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, b := shot(t, nil)
	if code, _ := r.post(b); code != http.StatusOK {
		t.Fatalf("first snapshot: %d\n%s", code, r.log)
	}
	c := r.collector()
	if asked(t, c) {
		t.Fatal("the collector was asked for a snapshot before ingest asked")
	}
	fake.Mu.Lock()
	fake.SnapshotNow = true
	fake.Mu.Unlock()
	r.gate.Tick(context.Background())
	if !asked(t, c) {
		t.Fatalf("ingest's request didn't reach the collector\n%s", r.log)
	}
	if asked(t, c) {
		t.Fatal("one request was passed on twice")
	}
	if h := r.gate.Health(); !h.SnapshotOnRequest {
		t.Fatal("the gatekeeper's health doesn't say it takes snapshot requests")
	}
	fake.Mu.Lock()
	last := fake.Health[len(fake.Health)-1]
	fake.Mu.Unlock()
	if last["snapshot_on_request"] != true {
		t.Fatalf("ingest got health %v, want snapshot_on_request", last)
	}
}

// check a request the collector doesn't collect in time is dropped
func TestSnapshotRequestExpires(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, b := shot(t, nil)
	if code, _ := r.post(b); code != http.StatusOK {
		t.Fatalf("first snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.SnapshotNow = true
	fake.Mu.Unlock()
	r.gate.Tick(context.Background())
	r.ahead(requestFor + time.Minute)
	if asked(t, r.collector()) {
		t.Fatal("a stale request reached the collector")
	}
}

// check only the collector can ask, and a stranger learns nothing
func TestSnapshotRequestNeedsTheCollector(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, b := shot(t, nil)
	if code, _ := r.post(b); code != http.StatusOK {
		t.Fatalf("first snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.SnapshotNow = true
	fake.Mu.Unlock()
	r.gate.Tick(context.Background())
	req, err := http.NewRequest(http.MethodPost, r.server.URL+PathSnapshotRequest, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer not-the-collector")
	res, err := r.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("a stranger got %d", res.StatusCode)
	}
	// the stranger didn't take the collector's request
	if !asked(t, r.collector()) {
		t.Fatal("a stranger's call cleared the request")
	}
}

// check nothing is passed on while locked down, no snapshot would leave the cluster
func TestSnapshotRequestWhileLockedDown(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, clean := shot(t, nil)
	if code, _ := r.post(clean); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	_, bad := shot(t, planted)
	if code, _ := r.post(bad); code != http.StatusLocked {
		t.Fatalf("planted snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.SnapshotNow = true
	fake.Mu.Unlock()
	r.gate.Tick(context.Background())
	if asked(t, r.collector()) {
		t.Fatal("a request was passed on while locked down")
	}
}

// check the collector's path is the gatekeeper's, the collector doesn't link this package
func TestCollectorPathsMatch(t *testing.T) {
	if PathSnapshotRequest != "/v1/snapshot-request" || PathSnapshots != "/v1/snapshots" {
		t.Fatal("the collector posts to /v1/snapshots and /v1/snapshot-request, internal/agent/gate.go")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
