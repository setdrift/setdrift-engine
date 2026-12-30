// tells if text from ingest or a proxy may hold a token of any shape, for log lines only, so a shape no detector knows still never reaches a log

package uplink

import "regexp"

// authScheme matches an auth scheme or an API key's name and 16 or more token signs after it, like Bearer x or api-key: x, whatever x looks like
var authScheme = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:bearer|basic|digest|negotiate|apikey|api[-_]key|authorization)(?:[^a-z0-9]|$)\s*[:=]?\s*["']?[A-Za-z0-9+/=._~-]{16,}`)

// tokenRun matches a run of 20 or more letters, digits and base64 signs, long enough to be a token, a run with a dash or a dot between its parts, like a UUID or a host, isnt one
var tokenRun = regexp.MustCompile(`[A-Za-z0-9+/=_]{20,}`)

// digit and letter tell what a run holds, a run of letters alone is a word and of digits alone a number
var (
	digit  = regexp.MustCompile(`[0-9]`)
	letter = regexp.MustCompile(`[A-Za-z]`)
)

// TokenLike tells if text may hold a token, an auth scheme or a token's name with a value after it, or a long run that mixes letters and digits
// its for log lines, where text nobody needs whole is left out rather than kept, the agent and the gatekeeper run it beside their own credential check
func TokenLike(text string) bool {
	if authScheme.MatchString(text) {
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
