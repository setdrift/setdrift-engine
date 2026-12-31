// gives every layer of a text Holds looks at, for a test that checks many values against one text

package leakfixture

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Layers gives back text and every text Holds looks at under it, decoded once, so a test checking many values against one text decodes it once
// a value Holds finds in text is in one of the layers, plainly
func Layers(text string) []string {
	var out []string
	seen := map[string]bool{}
	layers(text, maxDepth, &out, seen)
	return out
}

// layers adds text and what is decoded from it to out, as holds walks it
func layers(text string, depth int, out *[]string, seen map[string]bool) {
	if seen[text] {
		return
	}
	seen[text] = true
	*out = append(*out, text)
	if depth == 0 {
		return
	}
	if t := strings.TrimSpace(text); len(t) > 1 && (t[0] == '{' || t[0] == '[') {
		var doc any
		if json.Unmarshal([]byte(t), &doc) == nil {
			for _, e := range jsonStrings(doc) {
				layers(e, depth, out, seen)
			}
		}
	}
	if w := unspaced(text); w != text || hexText.MatchString(w) {
		if b, err := hex.DecodeString(w); err == nil {
			layers(inflated(b), depth-1, out, seen)
		}
		if w != text {
			layers(w, depth, out, seen)
		}
	}
	for _, run := range encodedRun.FindAllString(text, -1) {
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			b, err := enc.DecodeString(run)
			if err != nil {
				b, err = enc.DecodeString(strings.TrimRight(run, "="))
			}
			if err != nil {
				continue
			}
			layers(inflated(b), depth-1, out, seen)
			break
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
