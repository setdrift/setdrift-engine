// names testguard.Heavy for this package's tests, so a test file marks a heavy test with one call and no import of its own

package redact

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/testguard"
)

// heavy skips a test under the race detector, invoking testguard.Heavy, its defined in internal/testguard
// CI runs every test of this package without the race detector too, in its heavy job, so a skipped test still runs
func heavy(t testing.TB) {
	t.Helper()
	testguard.Heavy(t)
}

// Heavy is heavy for the external redact_test package, whose test files can't see heavy
var Heavy = heavy

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
