// Package cputime counts the processor time a call takes, for the tests that tell linear work from quadratic
// time spent waiting for a busy machine isnt counted, so their ratios hold under load
package cputime

import (
	"runtime"
	"time"
)

// Of runs f on one processor, so the garbage collector's idle workers add nothing, and gives back the processor time the process used meanwhile
// nothing else may run in the process, so a test that calls it isnt parallel
func Of(f func()) time.Duration {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	runtime.GC()
	start := used()
	f()
	return used() - start
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
