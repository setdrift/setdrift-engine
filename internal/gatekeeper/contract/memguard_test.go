// the memory and time ceilings for this package's tests, which check crafted snapshots, so a regression that lets one through to its check fails in seconds and never takes the machine's memory

package contract

import (
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/testguard"
)

// TestMain runs the package's tests under testguard's process ceiling
func TestMain(m *testing.M) { testguard.Main(m, testguard.Process) }

// guarded starts a guard of limit bytes and timeout, a timeout for a plain run, longer with the race detector on
func guarded(t *testing.T, limit uint64, timeout time.Duration) *testguard.Guard {
	t.Helper()
	return testguard.Start(limit, timeout)
}

// the ceiling and time for checking a crafted snapshot of as many costliest manifests as fit, which the prescan refuses before its check:
// decompressing and unmarshaling the body and the prescan's peeks grew the heap, garbage not yet collected included, 245 to 312 MiB on the Studio, so a ceiling at about twice that fails a check that runs on past the prescan within seconds
const (
	craftedCeiling = 512 << 20
	craftedTime    = 10 * time.Second
)

// the ceiling and time for checking one manifest as large as may be of any shape, real-looking or crafted, which reads at most about 11 MiB
const (
	oneCeiling = 128 << 20
	oneTime    = 30 * time.Second
)

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
