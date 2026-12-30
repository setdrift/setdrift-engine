//go:build unix

package cputime

import (
	"syscall"
	"time"
)

// used gives the processor time the process has used, in its own code and in the kernel
func used() time.Duration {
	var u syscall.Rusage
	// asking about the process itself cant fail
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
