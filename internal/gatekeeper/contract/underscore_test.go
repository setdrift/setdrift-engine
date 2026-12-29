// tests that a strong format joined to other text by an _ still hits, on either side, when the format's own characters cant hold an _
// every credential shape is put together from parts here, so no file holds one whole

package contract

import (
	"strings"
	"testing"
)

// check each format glued after an _ and before one hits as its rule
func TestDetectGluedByUnderscore(t *testing.T) {
	cases := map[string]string{
		"aws-key":      fakeKey,
		"github-token": "ghp" + "_" + strings.Repeat("a1B2", 9),
		"slack-token":  "xox" + "b-" + strings.Repeat("1234567890-", 3) + "abcdef",
		"stripe-key":   "sk" + "_live_" + strings.Repeat("a1B2", 6),
	}
	// a fine-grained token can hold an _, so its checked after one only, an _ after it is its own
	if got := detect("prod_" + "github" + "_pat_" + strings.Repeat("a1B2c3D4", 10)); got != "github-token" {
		t.Errorf("a fine-grained GitHub token after an _: got %q", got)
	}
	for rule, s := range cases {
		for _, v := range []string{"prod_" + s, s + "_prod", "prod_" + s + "_prod"} {
			if got := detect(v); got != rule {
				t.Errorf("%s joined by an _, %d characters: got %q", rule, len(v), got)
			}
		}
	}
}

// check a letter or digit right before a GitHub token still isnt a boundary
func TestDetectGitHubAfterLetter(t *testing.T) {
	if got := detect("x" + "ghp" + "_" + strings.Repeat("a1B2", 9)); got == "github-token" {
		t.Errorf("a GitHub token after a letter hit %s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
