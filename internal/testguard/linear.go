// bounds how a scan's work grows with its input by counting the work, never by timing it, so the bound holds however busy the machine is

package testguard

import (
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/workcount"
)

// Linear checks that large does at most maxRatio times the work small does, counted by workcount.Count, the bytes handed to the scan's patterns and the steps of its loops
// a count is the same on every run, so the check never flakes, and maxRatio sits between the input's own growth and its square, so a scan gone quadratic fails it
// both run under a guard of limit and timeout too, invoking Run, a backstop for work no count sees, like a loop no Add was put in, it fails only far past a plain run's time
// it gives back the ratio and both counts, the test calling it must not run in parallel
func Linear(t testing.TB, what string, small, large func(), maxRatio float64, limit uint64, timeout time.Duration) (ratio float64, smallWork, largeWork int64) {
	t.Helper()
	Run(t, limit, timeout, func() { smallWork = workcount.Count(small) })
	Run(t, limit, timeout, func() { largeWork = workcount.Count(large) })
	ratio = float64(largeWork) / float64(max(smallWork, 1))
	t.Logf("%s: work %d then %d, ratio %.2f", what, smallWork, largeWork, ratio)
	// checking if the count saw any work, a scan that counts none proves nothing
	if smallWork == 0 {
		t.Errorf("%s: no work counted, the scan's patterns arent made by workcount.MustCompile or its loops call no workcount.Add", what)
	}
	if ratio > maxRatio {
		t.Errorf("%s: did %.1f times the work on the larger input, the limit %.0f, it grows faster than the input", what, ratio, maxRatio)
	}
	return ratio, smallWork, largeWork
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
