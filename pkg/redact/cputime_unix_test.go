//go:build unix

package redact_test

import (
	"syscall"
	"time"
)

// cpuTime gives back the CPU time this process has used so far, user and system, which other work on the machine doesnt add to the way it adds to wall-clock time
func cpuTime() time.Duration {
	var u syscall.Rusage
	// checking if the kernel gave it, if not theres no CPU time to go by and the caller uses wall-clock time
	if syscall.Getrusage(syscall.RUSAGE_SELF, &u) != nil {
		return 0
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
