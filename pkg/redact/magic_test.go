// tests that the collector's deep judges a magic number by what its stream gives, never by the header alone, and answers testmagic's table as the gatekeeper's deep does

package redact

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/testmagic"
)

// magicVerdict gives back what deep, with a full budget, does with raw, in testmagic's words, a credential as its reason
func magicVerdict(raw []byte) string {
	b := newBudget()
	why := deep(raw, b)
	switch {
	case why == tooDeep || why == "" && b.sealed:
		return testmagic.Deep
	case why == "" && b.refused > 0:
		return testmagic.Inflate
	case why == "":
		return testmagic.Pass
	}
	return why
}

// check that a magic number with nothing behind it passes, a stream that ends cleanly or inflates to text doesnt, and xz never does, as the gatekeeper's deep judges them
func TestMagicHeaders(t *testing.T) {
	for _, c := range testmagic.Cases() {
		if got := magicVerdict(c.Raw); got != c.Want {
			t.Errorf("%s: got %s, want %s", c.Name, got, c.Want)
		}
	}
}

// check that random bodies behind each magic number get the verdicts testmagic records for both checkers, the gatekeeper's test compares its own to the same numbers
func TestMagicBodiesParity(t *testing.T) {
	counts, hash := testmagic.BodyAnswers(magicVerdict)
	t.Logf("magic bodies: %v, hash %d", counts, hash)
	if hash != testmagic.BodyHash || len(counts) != len(testmagic.BodyCounts) {
		t.Fatalf("got %v with hash %d, want %v with hash %d, the two checkers no longer judge alike", counts, hash, testmagic.BodyCounts, testmagic.BodyHash)
	}
	for k, n := range testmagic.BodyCounts {
		if counts[k] != n {
			t.Errorf("%s: %d, want %d", k, counts[k], n)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
