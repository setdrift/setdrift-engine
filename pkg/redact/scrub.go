// replaces only the secret parts of a value of more than one line, like one password line in a 400-line grafana.ini, so the rest still diffs and reads as it was
// a value of one line, or one that cant be split safely, is replaced whole

package redact

import (
	"regexp"
	"strings"
)

// maxScrubs is the most replacements made in one line before the whole line is replaced
const maxScrubs = 8

// privateKeyBlock matches a PEM private key from its BEGIN line to its END line, which spans lines and is replaced as one
var privateKeyBlock = regexp.MustCompile(`-----BEGIN[ A-Z0-9]*PRIVATE KEY(?: BLOCK)?-----[\s\S]*?-----END[ A-Z0-9]*PRIVATE KEY(?: BLOCK)?-----`)

// scrub takes a value judge found a secret in and gives it back with the secret parts replaced with Placeholder
// a value of one line is replaced whole, a longer one line by line, keeping each line that holds no secret
// when the value still holds a secret once its lines are done, a secret that spans lines, its replaced whole
// a value that could hold a webhook URL is scrubbed by the narrow patterns first, then what they left by the current ones, so every line or value they replaced whole still is (narrowSet in patterns.go)
func scrub(s string) string {
	// checking if its one line, if so its replaced whole
	if !strings.Contains(s, "\n") {
		return Placeholder
	}
	// checking if it could hold a webhook URL, if so the narrow patterns scrub it first, invoking scrubIn, its defined below
	if strings.Contains(strings.ToLower(s), "hook") {
		if s = scrubIn(narrowSet, s); s == Placeholder {
			return s
		}
	}
	return scrubIn(currentSet, s)
}

// scrubIn takes a set of patterns and a value of more than one line judge found a secret in, and gives it back with the secret lines scrubbed by them, or replaced whole
func scrubIn(ps *patternSet, s string) string {
	out := privateKeyBlock.ReplaceAllString(s, Placeholder)
	lines := strings.Split(out, "\n")
	// going through the lines, replacing the secret in each one that holds one
	for i, l := range lines {
		// invoking judgeIn to check the line on its own, its defined in assign.go
		if judgeIn(ps, l) != "" {
			// invoking scrubLine to replace the secret in the line, its defined below
			lines[i] = scrubLine(ps, l)
		}
	}
	out = strings.Join(lines, "\n")
	// checking if the value as a whole still holds a secret, if so its replaced whole
	if judgeIn(ps, out) != "" {
		return Placeholder
	}
	return out
}

// scrubLine takes one line that holds a secret and gives it back with the secret replaced, the credential itself, an assigned value, or the whole line after its indent
func scrubLine(ps *patternSet, l string) string {
	cur := l
	// replacing each credential the patterns find, by its own span, up to maxScrubs of them
	for range maxScrubs {
		// invoking matchSpan to find a credential and where it is, its defined in patterns.go
		why, start, end := matchSpan(ps, cur)
		// checking if theres none left
		if why == "" {
			break
		}
		cur = cur[:start] + Placeholder + cur[end:]
	}
	// checking if the line is clean now
	if judgeIn(ps, cur) == "" {
		return cur
	}
	// checking if the line assigns a value, like admin_password = x, if so only the value is replaced, keeping its quotes
	if m := assignment.FindStringSubmatchIndex(cur); m != nil && m[4] >= 0 && m[5] > m[4] {
		v := cur[m[4]:m[5]]
		start, end := m[4], m[5]
		// checking if the value is quoted, if so the quotes stay
		if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
			start, end = start+1, end-1
		}
		candidate := cur[:start] + Placeholder + cur[end:]
		// checking if thats enough to make the line clean
		if judgeIn(ps, candidate) == "" {
			return candidate
		}
	}
	indent := l[:len(l)-len(strings.TrimLeft(l, " \t"))]
	return indent + Placeholder
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
