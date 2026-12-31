// tests that the gatekeeper's deep judges a magic number by what its stream gives, never by the header alone, and answers testmagic's table as the collector's deep does

package contract

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/testmagic"
)

// magicVerdict gives back what deep, with a full budget, does with raw, in testmagic's words, a credential as its rule
func magicVerdict(raw []byte) string {
	c := newChecker()
	rule := c.deep(raw)
	if rule == "" {
		rule = c.stopped()
	}
	switch rule {
	case "":
		return testmagic.Pass
	case ruleDeep:
		return testmagic.Deep
	case ruleInflate:
		return testmagic.Inflate
	}
	return rule
}

// check that a magic number with nothing behind it passes, a stream that ends cleanly or inflates to text doesnt, and xz never does, as the collector's deep judges them
func TestMagicHeaders(t *testing.T) {
	for _, c := range testmagic.Cases() {
		if got := magicVerdict(c.Raw); got != c.Want {
			t.Errorf("%s: got %s, want %s", c.Name, got, c.Want)
		}
	}
}

// check that random bodies behind each magic number get the verdicts testmagic records for both checkers, the collector's test compares its own to the same numbers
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

// check that the prescan guesses an inflate only for bytes stream inflates as gzip, zstd or bzip2, not for others that share their first two or three bytes
func TestCompressedStartAsStream(t *testing.T) {
	for _, c := range testmagic.Cases() {
		if c.Name != "xz's header alone" && !compressedStart(c.Raw) {
			t.Errorf("%s: not guessed compressed", c.Name)
		}
	}
	for _, raw := range [][]byte{{0x1f, 0x8b, 0x00, 0x00, 0x01}, []byte("BZh: a run's text"), []byte("BZh9 and more"), {0xfd, '7', 'z', 'X', 'Z', 0}} {
		if compressedStart(raw) {
			t.Errorf("%x: guessed compressed, stream doesnt inflate it", raw)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
