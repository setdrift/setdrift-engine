//go:build !unix

package redact_test

import "time"

// cpuTime gives back 0 where theres no getrusage, so the speed budget goes by wall-clock time
func cpuTime() time.Duration { return 0 }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
