// tests that the gatekeeper's run-on check answers the shared runs exactly as the other detector's does, both match testnames' fingerprint

package contract_test

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/testnames"
)

// check that WordsRunTogether reads the same runs as words as the other detector's check, by testnames' count and hash of every answer
func TestRunOnParity(t *testing.T) {
	// invoking RunOnAnswers, its defined in internal/testnames
	words, hash := testnames.RunOnAnswers(contract.WordsRunTogether)
	t.Logf("run-on parity: %d of %d runs read as words, hash %d", words, len(testnames.RunOnInputs()), hash)
	if words != testnames.RunOnWords || hash != testnames.RunOnHash {
		t.Errorf("WordsRunTogether read %d runs as words with hash %d, want %d with hash %d, the two detectors no longer answer alike", words, hash, testnames.RunOnWords, testnames.RunOnHash)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
