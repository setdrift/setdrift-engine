// Package cputime times work by the CPU it takes rather than by the clock on the wall, for the tests that bound how long work takes
// a busy machine stretches wall time, a thread waiting for a core takes no CPU, so a bound on CPU time holds however loaded the host is
// no product code imports it, only tests
package cputime

import (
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
