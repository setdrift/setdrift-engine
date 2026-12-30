package redact

import (
	"errors"
	"fmt"
	"html"
	"strings"
	"testing"
)

// each way a character of a credential's shape gets written, over a whole text
var encodings = map[string]func(string) string{
	"plain":      func(s string) string { return s },
	"url":        func(s string) string { return each(s, "=&?:@\"", "%%%02X") },
	"url lower":  func(s string) string { return each(s, "=&?:@\"", "%%%02x") },
	"url twice":  func(s string) string { return strings.ReplaceAll(each(s, "=&?:@\"", "%%%02X"), "%", "%25") },
	"url thrice": func(s string) string { return strings.ReplaceAll(each(s, "=&?:@\"", "%%%02X"), "%", "%2525") },
	"url very deep": func(s string) string {
		return strings.ReplaceAll(each(s, "=&?:@\"", "%%%02X"), "%", "%"+strings.Repeat("25", 9))
	},
	"json":           func(s string) string { return each(s, "=&?<>", `\u%04x`) },
	"json upper":     func(s string) string { return each(s, "=&?<>", `\u%04X`) },
	"json twice":     func(s string) string { return each(s, "=&?<>", `\\u%04x`) },
	"hex escape":     func(s string) string { return each(s, "=&?", `\x%02x`) },
	"html named":     func(s string) string { return html.EscapeString(s) },
	"html number":    func(s string) string { return each(s, "=&?", "&#%d;") },
	"html hex":       func(s string) string { return each(s, "=&?", "&#x%X;") },
	"url of json":    func(s string) string { return strings.ReplaceAll(each(s, "=&?", `\u%04x`), `\`, "%5C") },
	"json of url":    func(s string) string { return strings.ReplaceAll(each(s, "=&?", "%%%02X"), "%", `\u0025`) },
	"key escaped":    func(s string) string { return keyEscaped(s, `\u%04x`) },
	"key escaped up": func(s string) string { return keyEscaped(s, `\U%08X`) },
	"key url":        func(s string) string { return keyEscaped(s, "%%%02X") },
	"key html":       func(s string) string { return keyEscaped(s, "&#%d;") },
	"all json":       func(s string) string { return each(s, s, `\u%04x`) },
	"all url":        func(s string) string { return each(s, s, "%%%02X") },
}

// each writes each character of s that chars holds by format
func each(s, chars, format string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 128 && strings.ContainsRune(chars, r) {
			fmt.Fprintf(&b, format, r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// keyEscaped writes the fifth character of each key name in s by format, so no key reads as itself
func keyEscaped(s, format string) string {
	for _, k := range []string{"password", "Password", "PASSWORD", "signature", "Signature", "token"} {
		s = strings.ReplaceAll(s, k, k[:2]+fmt.Sprintf(format, k[2])+k[3:])
	}
	for _, k := range []string{"sig", "Sig", "SIG"} {
		s = strings.ReplaceAll(s, k+"=", k[:1]+fmt.Sprintf(format, k[1])+k[2:]+"=")
	}
	return s
}

// check a keyed or signed URL's secret is hidden however its text is encoded, in words of SetDrift's own, in what it wraps and in text from outside
func TestEncodedSecretsHidden(t *testing.T) {
	const v = "hunter2-x9"
	shapes := []string{
		"sv=2020&sig=" + v, "SV=2020&SIG=" + v, "Sv=2020&Sig=" + v,
		"https://acct.blob.core.windows.net/c/b?sv=2020&sig=" + v,
		"/c/b?sig=" + v, "X-Amz-Date=1&X-Amz-Signature=" + v, "a=1&x-goog-signature=" + v,
		"password=" + v, "PASSWORD=" + v, `{"password":"` + v + `"}`, `{"Password": "` + v + `"}`,
		"token: " + v, "https://user:" + v + "@h.acme.test",
	}
	for en, enc := range encodings {
		for _, s := range shapes {
			in := enc(s)
			for wn, got := range map[string]string{
				"own":     Scrub(errors.New("reading cfg " + in)),
				"wrapped": Scrub(fmt.Errorf("x: %w", errors.New(in))),
				"message": Message("reading cfg " + in),
			} {
				if strings.Contains(got, "nter2-x9") || strings.Contains(got, each(v, v, "%%%02X")) || strings.Contains(got, each(v, v, `\u%04x`)) {
					t.Errorf("%s %s of %q leaks: %q gives %q", en, wn, s, in, got)
				}
			}
		}
	}
}

// check words with escapes and no credential read as they did
func TestEncodedWordsKept(t *testing.T) {
	for _, s := range []string{
		"100% of pods are ready", "reading a%20b.yaml", `the pattern \u0041 doesn't match`, "a &amp; b", "disk is 95%5 full", `path C:\x41`,
		"https://h.acme.test/a%20b", "a%2541b", "a%252541b",
	} {
		if got := Message(s); got != s {
			t.Errorf("%q gives %q", s, got)
		}
	}
	// a decoded form never brings a control character into the log
	if got := Message(`%1b[2J %0Aforged pass%77ord=x`); strings.ContainsAny(got, "\x1b\n") {
		t.Errorf("%q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
