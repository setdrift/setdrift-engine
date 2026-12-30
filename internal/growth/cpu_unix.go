//go:build unix

// the process's CPU time on a unix system, from getrusage

package growth

import (
	"syscall"
	"time"
)

// cpu gives the CPU time, user and system, the process has spent so far, the wall clock when the system wont say
func cpu() time.Duration {
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		return time.Since(started)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// started is when the process started, for the wall clock cpu falls back to
var started = time.Now()

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
