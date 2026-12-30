// tests that the pending list follows the buffer through a long outage, and a request's URL in an error never reaches a log

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"
)

// check that while the destination is down for days, the pending list keeps only the snapshots the buffer still holds
func TestPendingFollowsBuffer(t *testing.T) {
	d := &fakeDest{outcome: Retry, err: errors.New("ingest down")}
	a, _ := newTestAgent(t, d)
	a.Buffer.MaxAge = 3 * time.Hour
	now := time.Now()
	a.Now = func() time.Time { return now }
	ctx := context.Background()
	// a timer snapshot an hour for three days, none taken
	for range 72 {
		a.snapshot(ctx, triggerTimer)
		now = now.Add(time.Hour)
	}
	n, _, dropped := a.Buffer.Stats()
	if dropped == 0 {
		t.Fatal("the buffer dropped nothing, the test needs it to")
	}
	if len(a.pending) != n {
		t.Fatalf("%d pending for %d buffered, want one for each", len(a.pending), n)
	}
	for _, p := range a.pending {
		if !a.Buffer.Has(p.id) {
			t.Fatalf("pending snapshot %s isn't in the buffer", p.id)
		}
	}
}

// check that an error quoting a request's URL is logged with the host and without the token in its query
func TestErrorTextHidesURLToken(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	err := fmt.Errorf("reading the kube-system namespace for the cluster fingerprint: %w",
		&url.Error{Op: "Get", URL: "https://shop.acme.example/k8s/clusters/c-1?token=made-up-tok", Err: errors.New("EOF")})
	// invoking fail, which logs and keeps the error by errorText, its defined in agent.go
	a.fail("fingerprint", err)
	for name, got := range map[string]string{"log": logs.String(), "health": a.Health().LastError, "ErrorText": ErrorText(err)} {
		if !strings.Contains(got, "shop.acme.example") || strings.Contains(got, "made-up-tok") {
			t.Errorf("%s: %q, want the host without the token", name, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
