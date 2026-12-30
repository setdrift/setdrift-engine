// tests that unescapedAll takes out every family of escape a value can write a character with, as often as it was put in, and leaves what isnt one as it is
// the gatekeeper's and the collector's copies have the same table

package contract

import "testing"

// check each family, escaped once and twice, and the near misses
func TestUnescapedAll(t *testing.T) {
	for in, want := range map[string]string{
		`\u0041\u004b`:              "AK",
		`\u004B`:                    "K",
		`\x41\x4b`:                  "AK",
		`\U00000041`:                "A",
		"&#65;&#x4B;&#X4b;":         "AKK",
		`\\u0041`:                   "A",
		`\\\\u0041`:                 "A",
		"%41":                       "%41",
		`\/\n`:                      "/\n",
		`\ud83d\ude00`:              "\U0001F600",
		`C:\\Users\\xavier`:         `C:\Users\xavier`,
		`\xZZ \U0011FFFF \u12`:      `\xZZ \U0011FFFF \u12`,
		"&#; &#x; &#65 &#99999999;": "&#; &#x; &#65 &#99999999;",
		"a & b, &amp;":              "a & b, &amp;",
	} {
		if got, _ := unescapedAll(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
