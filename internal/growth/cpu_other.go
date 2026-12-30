//go:build !unix

// the process's time on a system with no getrusage, the wall clock, as close as it gets

package growth

import "time"

// started is when the process started
var started = time.Now()

// cpu gives the wall clock since the process started, a system with no getrusage has no CPU time to give
func cpu() time.Duration { return time.Since(started) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
