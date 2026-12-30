// Package cputime times work by the CPU it takes rather than by the clock on the wall, for the tests that bound how work grows
// a busy machine stretches wall time, a thread waiting for a core takes no CPU, so a bound on CPU time holds however loaded the host is
// no product code imports it, only tests
package cputime

import (
	"math"
	"runtime"
	"time"
)

// Thread runs f on the calling goroutine locked to its OS thread and gives back the CPU time that thread spent in f
// f must do its work on that goroutine, work it hands to other goroutines isnt counted
// where the system has no clock for a thread's CPU it gives the wall time instead
func Thread(f func()) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	start, ok := threadNow()
	if !ok {
		begin := time.Now()
		f()
		return time.Since(begin)
	}
	f()
	end, _ := threadNow()
	return end - start
}

// Process gives back the CPU time, user and system, the whole process has spent so far, for a bound on work that can run on any thread
// where the system doesnt count it, it gives the wall time since the process started instead
func Process() time.Duration {
	if d, ok := processNow(); ok {
		return d
	}
	return time.Since(started)
}

// started is when the process started, close enough, for Process where the system doesnt count CPU time
var started = time.Now()

// Growth times small and large by Thread, taking turns, and gives back how many times longer large's fastest run took than small's, with both fastest runs
// taking turns means a busy stretch slows both alike, and the fastest run of each is the one the machine disturbed least
// it stops once the ratio is at most limit, after at most rounds turns, so work that grows within the limit stops early and work that grows faster runs every turn
func Growth(small, large func(), rounds int, limit float64) (ratio float64, smallBest, largeBest time.Duration) {
	smallBest, largeBest = time.Duration(math.MaxInt64), time.Duration(math.MaxInt64)
	// timing small twice first, the fastest of a few runs of it is the base every ratio divides by
	for range 2 {
		runtime.GC()
		smallBest = min(smallBest, Thread(small))
	}
	for range max(rounds, 1) {
		runtime.GC()
		smallBest = min(smallBest, Thread(small))
		runtime.GC()
		largeBest = min(largeBest, Thread(large))
		// a microsecond at least, so a base under the clock's tick never divides by zero
		ratio = float64(largeBest) / float64(max(smallBest, time.Microsecond))
		if ratio <= limit {
			break
		}
	}
	return ratio, smallBest, largeBest
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
