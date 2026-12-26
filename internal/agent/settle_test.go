// tests the settle timer, a burst of changes becomes one snapshot after quiet, and a cluster that never goes quiet still gets one

package agent

import (
	"testing"
	"time"
)

// check the due time across a burst, a reset, and the max wait
func TestSettle(t *testing.T) {
	t0 := time.Unix(1765900000, 0)
	s := settle{quiet: 60 * time.Second, maxWait: 5 * time.Minute}
	if _, ok := s.due(); ok {
		t.Fatal("due with no change")
	}
	s.change(t0)
	if at, _ := s.due(); !at.Equal(t0.Add(60 * time.Second)) {
		t.Fatalf("one change: due %v", at.Sub(t0))
	}
	// more changes push it back, 60 seconds after the last one
	s.change(t0.Add(30 * time.Second))
	s.change(t0.Add(50 * time.Second))
	if at, _ := s.due(); !at.Equal(t0.Add(110 * time.Second)) {
		t.Fatalf("burst: due %v", at.Sub(t0))
	}
	// a change every 30 seconds forever is cut off at the max wait
	for i := 0; i < 20; i++ {
		s.change(t0.Add(time.Duration(i) * 30 * time.Second))
	}
	if at, _ := s.due(); !at.Equal(t0.Add(5 * time.Minute)) {
		t.Fatalf("constant churn: due %v, want the 5m max wait", at.Sub(t0))
	}
	s.reset()
	if _, ok := s.due(); ok {
		t.Fatal("due after reset")
	}
	// the next burst starts its own max wait
	s.change(t0.Add(10 * time.Minute))
	if at, _ := s.due(); !at.Equal(t0.Add(11 * time.Minute)) {
		t.Fatalf("after reset: due %v", at.Sub(t0))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
