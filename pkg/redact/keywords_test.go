// checks that every value pattern has keywords, so none runs on every value by mistake, and that each keyword is in lower case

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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
