//go:build !(darwin || linux || freebsd || netbsd || openbsd)

package cputime

import "time"

// threadNow tells the system has no clock for a thread's CPU here, so Thread gives the wall time
func threadNow() (time.Duration, bool) { return 0, false }

// processNow tells the system doesnt count the process's CPU time here, so Process gives the wall time
func processNow() (time.Duration, bool) { return 0, false }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
