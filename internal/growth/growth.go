// Package growth times work by the CPU time the process spends on it rather than the wall clock, for the tests that check work grows linearly with its input
// a loaded machine stretches the wall clock of one run many times over, the CPU time a run takes barely moves, so a ratio of two lengths holds wherever the tests run
package growth

import (
	"runtime"
	"time"
)

// minRun is the least CPU time one run of PerCall times, a call quicker than that is repeated within the run, so the clock's grain never decides the time
// maxWait is the most wall clock a run goes on for to reach it, so work that spends next to no CPU, like a wait, still ends
const minRun, maxWait = 5 * time.Millisecond, 200 * time.Millisecond

// PerCall takes work and how many runs to time, and gives back the least CPU time one call of it took in any run, the least being the run the machine disturbed least
// each run calls it until at least minRun of CPU time, or maxWait of wall clock, has gone, and gives that CPU time divided by the calls
func PerCall(f func(), runs int) time.Duration {
	best := time.Duration(1<<63 - 1)
	for range max(runs, 1) {
		// a collection left over from before isnt counted against this run
		runtime.GC()
		// invoking cpu for the time so far, its defined in cpu_unix.go and cpu_other.go
		start, wall := cpu(), time.Now()
		calls := 0
		var took time.Duration
		for took < minRun && (calls == 0 || time.Since(wall) < maxWait) {
			f()
			calls++
			took = cpu() - start
		}
		best = min(best, took/time.Duration(calls))
	}
	return best
}

// Once takes work and gives back the CPU time one call of it took, for a test with a cap on the time a large input takes
func Once(f func()) time.Duration {
	runtime.GC()
	start := cpu()
	f()
	return cpu() - start
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
