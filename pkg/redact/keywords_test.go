// checks that every value pattern has keywords, so none runs on every value by mistake, and that each keyword is in lower case
// and that the words jsonWhy looks for before parsing cover every secret-like name

package redact

import (
	"strings"
	"testing"
)

// check that each kind of credential has keywords in lower case
func TestKeywordsCoverPatterns(t *testing.T) {
	// going through the patterns, each must have keywords
	for _, p := range valuePatterns {
		kws, ok := keywords[p.what]
		_, pre := prechecks[p.what]
		// checking if the kind has keywords or a precheck
		if !ok && !pre {
			t.Errorf("%s has no keywords", p.what)
		}
		// checking that each is in lower case, the value is lowered before the check
		for _, k := range kws {
			if k != strings.ToLower(k) {
				t.Errorf("%s keyword %q isnt lower case", p.what, k)
			}
		}
	}
}

// check that every word secretName takes for secret-like holds one of nameWords, so jsonWhy never skips JSON text with a secret-like name in it
func TestNameWordsCoverNames(t *testing.T) {
	words := []string{"key", "secretid"}
	// collecting the words from each list in names.go
	for w := range secretSegments {
		words = append(words, w)
	}
	for w := range lastSegments {
		words = append(words, w)
	}
	words = append(words, secretSuffixes...)
	// going through each word, it must hold a name word
	for _, w := range words {
		held := false
		for _, n := range nameWords {
			if strings.Contains(w, n) {
				held = true
			}
		}
		// checking if none is in it
		if !held {
			t.Errorf("%s holds none of nameWords", w)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
