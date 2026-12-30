// tells if text from ingest or a proxy may hold a token of any shape, for log lines only, so a shape no detector knows still never reaches a log

package uplink

import (
	"regexp"
	"strings"
)

// authScheme matches an auth scheme or an API key's name and 8 or more token signs after it, like Bearer x or api-key: x, whatever x looks like
// basic is left to basicScheme, plain wording like basic validation follows it often
var authScheme = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:bearer|digest|negotiate|apikey|api[-_]key|authorization)(?:[^a-z0-9]|$)\s*[:=]?\s*["']?[A-Za-z0-9+/=._~-]{8,}`)

// basicScheme matches Basic and base64 after it, 12 or more signs with a digit, a plus, a slash or padding in them
var basicScheme = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])basic\s+[A-Za-z0-9+/]*[0-9+/=][A-Za-z0-9+/=]*`)

// tokenRun matches a run of 20 or more letters, digits and base64 signs, long enough to be a token, a run with a dash or a dot between its parts, like a UUID or a host, isnt one
var tokenRun = regexp.MustCompile(`[A-Za-z0-9+/=_]{20,}`)

// digit and letter tell what a run holds, a run of letters alone is a word and of digits alone a number
var (
	digit  = regexp.MustCompile(`[0-9]`)
	letter = regexp.MustCompile(`[A-Za-z]`)
)

// TokenLike tells if text may hold a token, an auth scheme or a token's name with a value after it, or a long run that mixes letters and digits
// its for log lines, where text nobody needs whole is left out rather than kept, the agent and the gatekeeper run it beside their own credential check
// the text is judged as written and with every character outside printable ASCII taken out, so a zero-width or control character inside a token doesnt split it
func TokenLike(text string) bool {
	return tokenLike(text) || tokenLike(printable(text))
}

// printable gives back text with every character outside printable ASCII taken out
func printable(text string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return -1
		}
		return r
	}, text)
}

// tokenLike is TokenLike of text as it is
func tokenLike(text string) bool {
	if authScheme.MatchString(text) {
		return true
	}
	// checking Basic with base64 of 12 or more signs after it
	if m := basicScheme.FindString(text); len(strings.TrimSpace(m)) >= len("basic ")+12 {
		return true
	}
	// going through the long runs, one mixing letters and digits may be a token
	for _, run := range tokenRun.FindAllString(text, -1) {
		if digit.MatchString(run) && letter.MatchString(run) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
