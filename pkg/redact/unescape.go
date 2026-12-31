// judges error text as it is and again with its escapes undone, so a credential or its key name written as %3D, \u0026 or &#61; is hidden as the plain one is

package redact

import (
	"html"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxEscapeLayers is the most layers of escapes undone, a word with more is left out
const maxEscapeLayers = 4

// escape matches one escape: \u0026, \U00000026 and \x26 with any number of backslashes, a run of URL-encoded bytes, or an HTML entity
var escape = workcount.MustCompile(`\\+(?:u[0-9a-fA-F]{4}|U[0-9a-fA-F]{8}|x[0-9a-fA-F]{2})|(?:%[0-9a-fA-F]{2})+|&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[A-Za-z]{2,8});`)

// unescapedLayer undoes one layer of the escapes in s, one that stands for a control character is kept as written, so decoding never brings one into a log
func unescapedLayer(s string) string {
	// checking if theres anything an escape starts with
	if !strings.ContainsAny(s, `\%&`) {
		return s
	}
	return escape.ReplaceAllStringFunc(s, func(e string) string {
		var out string
		switch e[0] {
		case '&':
			out = html.UnescapeString(e)
		case '%':
			var b []byte
			for i := 1; i < len(e); i += 3 {
				n, _ := strconv.ParseUint(e[i:i+2], 16, 8)
				b = append(b, byte(n))
			}
			out = string(b)
		default:
			n, err := strconv.ParseUint(strings.TrimLeft(e, `\`)[1:], 16, 32)
			if err != nil || n > unicode.MaxRune {
				return e
			}
			out = string(rune(n))
		}
		if !utf8.ValidString(out) || strings.ContainsFunc(out, func(r rune) bool { return !unicode.IsPrint(r) }) {
			return e
		}
		return out
	})
}

// everyEncoding takes text and a redactor of its plain form, and gives back the text redacted, as it is and then with each layer of its escapes undone, up to maxEscapeLayers
// the decoded form is given only when the redactor finds something in it, otherwise the text reads as it did
// a word with more layers than are undone is left out, as what it holds cant be judged
func everyEncoding(s string, redact func(string) string) string {
	out := redact(s)
	d := out
	for range maxEscapeLayers {
		next := unescapedLayer(d)
		if next == d {
			return out
		}
		d = next
		if r := redact(d); r != d {
			out, d = r, r
		}
	}
	// checking if a layer is left
	if unescapedLayer(d) == d {
		return out
	}
	return credentialWord.ReplaceAllStringFunc(out, func(w string) string {
		bare := w
		for range maxEscapeLayers {
			bare = unescapedLayer(bare)
		}
		if unescapedLayer(bare) != bare {
			return Placeholder
		}
		return w
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
