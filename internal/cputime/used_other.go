//go:build !unix

package cputime

import "time"

// started is when the package loaded
var started = time.Now()

// used gives the wall time, where there's no getrusage
func used() time.Duration { return time.Since(started) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
