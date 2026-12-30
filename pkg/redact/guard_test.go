// runs this package's tests under testguard's process ceiling, the collector's redaction is fed compressed, deeply encoded and fanned-out values, so a regression that stops refusing one fails in seconds instead of taking the machine's memory

package redact_test

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/testguard"
)

// TestMain runs the package's tests under testguard's process ceiling
func TestMain(m *testing.M) { testguard.Main(m, testguard.Process) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
