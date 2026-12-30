//go:build !unix

package testguard

import "time"

// CPU gives back 0 where theres no getrusage, so the caller goes by wall-clock time
func CPU() time.Duration { return 0 }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
