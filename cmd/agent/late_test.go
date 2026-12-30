// checks the wait for the NetworkPolicy ends with a deadline that passed, though its timer hasnt fired

package main

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/agent"
)

// passed is a context whose deadline has passed and whose timer hasnt fired, so its Err is still nil and its Done never closes
type passed struct{ context.Context }

func (passed) Deadline() (time.Time, bool) { return time.Now().Add(-time.Millisecond), true }

// check that waitForPolicy gives the failed check back at once, rather than trying again
func TestWaitForPolicyPastDeadline(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		done <- waitForPolicy(passed{context.Background()}, &agent.Gate{Address: "127.0.0.1:1"}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("want the failed check")
		}
	case <-time.After(2 * time.Second):
		t.Error("still waiting after the deadline passed")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
