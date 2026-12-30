// tests that Spent counts the work a test does, not the time it waited

package testguard

import (
	"testing"
	"time"
)

// check that Spent counts the CPU time and bytes f used, and not the wall-clock time it waited
func TestSpent(t *testing.T) {
	if CPU() <= 0 {
		t.Skip("no CPU time to go by here, Spent goes by wall-clock time")
	}
	var hold []byte
	took, alloc := Spent(func() {
		hold = make([]byte, 8<<20)
		time.Sleep(200 * time.Millisecond)
	})
	if took >= 150*time.Millisecond {
		t.Errorf("Spent counted %s for a 200ms sleep", took)
	}
	if alloc < 8<<20 {
		t.Errorf("Spent counted %d bytes, want 8 MiB at least", alloc)
	}
	_ = hold
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
