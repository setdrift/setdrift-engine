// tests that the collector's run-on check answers the shared runs exactly as the other detector's does, both match testnames' fingerprint

package redact_test

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/testnames"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that RunOnName reads the same runs as words as the other detector's check, by testnames' count and hash of every answer
func TestRunOnParity(t *testing.T) {
	// invoking RunOnAnswers, its defined in internal/testnames
	words, hash := testnames.RunOnAnswers(redact.RunOnName)
	t.Logf("run-on parity: %d of %d runs read as words, hash %d", words, len(testnames.RunOnInputs()), hash)
	if words != testnames.RunOnWords || hash != testnames.RunOnHash {
		t.Errorf("RunOnName read %d runs as words with hash %d, want %d with hash %d, the two detectors no longer answer alike", words, hash, testnames.RunOnWords, testnames.RunOnHash)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
