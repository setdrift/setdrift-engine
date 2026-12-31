// the CPU time and bytes a test's work takes, which a busy machine doesnt add to the way it adds to wall-clock time, for the bounds of tests that feed crafted input

package testguard

import (
	"runtime"
	"time"
)

// Spent runs f and gives back the CPU time it took, wall-clock time where theres no CPU time to go by, and the bytes it allocated
// the CPU time is the whole process's, so it counts the garbage collector's work for f too, a test using it must not run in parallel
// a test bounds its work or its CPU time with it, scaled by Within for the mode the tests run in, never its wall-clock time, which a busy machine stretches past any limit
func Spent(f func()) (time.Duration, uint64) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	before := ms.TotalAlloc
	cpu, wall := CPU(), time.Now()
	f()
	took := CPU() - cpu
	// checking if theres CPU time to go by, if not its wall-clock time
	if cpu <= 0 {
		took = time.Since(wall)
	}
	runtime.ReadMemStats(&ms)
	return took, ms.TotalAlloc - before
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
