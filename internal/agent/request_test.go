// tests the snapshot ingest asks for in its answer to a health report, directly and through the gatekeeper

package agent

import (
	"context"
	"sync"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// check a request in the health answer takes one more snapshot, sent even though nothing changed, chained to the last, and a second request within a minute is skipped
func TestIngestAsksForASnapshot(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, _ := newIngestAgent(t, fake, "acme-token")
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	if a.reportHealth(ctx) {
		t.Fatal("a 204 read as a request")
	}
	fake.Mu.Lock()
	if fake.Health[0]["snapshot_on_request"] != true {
		t.Fatalf("health %v doesn't say the agent takes requests", fake.Health[0])
	}
	fake.SnapshotNow = true
	fake.Mu.Unlock()
	if !a.reportHealth(ctx) {
		t.Fatal("the request in the health answer wasn't read")
	}
	if err := a.requested(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Mu.Lock()
	if len(fake.Snapshots) != 2 {
		fake.Mu.Unlock()
		t.Fatalf("ingest has %d snapshots, want 2, last error %q", len(fake.Snapshots), a.lastErr)
	}
	first, _ := snapshot.Unmarshal(fake.Snapshots[0].Body)
	second, _ := snapshot.Unmarshal(fake.Snapshots[1].Body)
	firstBody := fake.Snapshots[0].Body
	fake.Mu.Unlock()
	if second.GetSequence() != first.GetSequence()+1 || second.GetPreviousSnapshotSha256() != snapshot.SHA256(firstBody) {
		t.Fatalf("the requested snapshot isn't chained: sequence %d previous %q", second.GetSequence(), second.GetPreviousSnapshotSha256())
	}
	// asked again at once, the agent waits out the gap
	if err := a.requested(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Mu.Lock()
	n := len(fake.Snapshots)
	fake.Mu.Unlock()
	if n != 2 {
		t.Fatalf("a second request within a minute took a snapshot, ingest has %d", n)
	}
	// a minute on, it takes one again
	a.Now = func() time.Time { return time.Now().Add(minRequestGap + time.Second) }
	if err := a.requested(ctx); err != nil {
		t.Fatal(err)
	}
	fake.Mu.Lock()
	n = len(fake.Snapshots)
	fake.Mu.Unlock()
	if n != 3 {
		t.Fatalf("a request after the gap took no snapshot, ingest has %d", n)
	}
}

// check an answer that isn't a request asks for nothing, as an ingest older than the field answers
func TestHealthAnswerWithoutRequest(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	reply, err := in.ReportHealth(ctx, a.Health())
	if err != nil || reply.SnapshotNow {
		t.Fatalf("a 204 gave %+v, %v", reply, err)
	}
}

// requestDest is a destination that passes on a request, as the gatekeeper does for its collector
type requestDest struct {
	fakeDest
	mu   sync.Mutex
	want bool
}

func (d *requestDest) SnapshotRequested(context.Context) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	w := d.want
	d.want = false
	return w, nil
}

func (d *requestDest) sent() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.got)
}

func (d *requestDest) Send(ctx context.Context, e Entry) (Outcome, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fakeDest.Send(ctx, e)
}

// check a collector asks its destination for requests while it runs, and takes the snapshot asked for
func TestCollectorTakesRequestedSnapshot(t *testing.T) {
	old := requestEvery
	requestEvery = 20 * time.Millisecond
	t.Cleanup(func() { requestEvery = old })
	d := &requestDest{fakeDest: fakeDest{outcome: Delivered}}
	a, _ := newTestAgent(t, d)
	a.Interval, a.HealthInterval = time.Hour, time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, func() bool { return d.sent() == 1 })
	d.mu.Lock()
	d.want = true
	d.mu.Unlock()
	waitFor(t, func() bool { return d.sent() == 2 })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// waitFor waits up to signalWait for ok, a passing test never waits it out, a busy machine can hold what it waits on for seconds
func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(signalWait)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
