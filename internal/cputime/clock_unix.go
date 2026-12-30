//go:build darwin || linux || freebsd || netbsd || openbsd

package cputime

import (
	"time"

	"golang.org/x/sys/unix"
)

// threadNow gives back the CPU time the calling thread has spent so far, and whether the system could tell
func threadNow() (time.Duration, bool) {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts); err != nil {
		return 0, false
	}
	return time.Duration(ts.Nano()), true
}

// processNow gives back the CPU time, user and system, the process has spent so far, and whether the system could tell
func processNow() (time.Duration, bool) {
	var ru unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &ru); err != nil {
		return 0, false
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano()), true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
