// redacts text from outside SetDrift, like an API server's or a webhook's error, before a finding keeps or shows it
// it fails closed: once a line names a credential-like key, a flag or an auth scheme, the rest of that line goes, and a YAML block under the key goes with it

package redact

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode/utf8"
)

// the parts of messageKey, put together below
const (
	// a key name that holds a credential, a longer name can end with it, like db_password, apiToken or client_secret
	longKeys = `[a-z0-9_.-]*(?:password|passwd|passphrase|secret|token|api[_-]?key|private[_-]?key|access[_-]?key|authorization|credentials?|cookie)`
	// a short key name, only on its own or after punctuation, like data.key or X-Auth-Token, as it can end an ordinary word
	shortKeys = `(?:^|[^a-z0-9])(?:key|pass|pwd|auth|x-auth[a-z0-9_-]*|session)`
	// a quote around the key, plain, Go-escaped as \" or URL-encoded
	quote = `(?:\\?["']|%22|%27)?`
	// what parts a key from its value, = or :, URL-encoded too, with the spaces around it
	sep = `(?:\s|%20|\+)*(?:=|:|%3d|%3a)(?:\s|%20|\+)*` + quote + `(?:\s|%20|\+)*`
	// an auth scheme after the key, so its kept and the value after it goes
	scheme = `(?:(?:bearer|basic|token|negotiate|digest)(?:\s|%20|\+)+)?`
	// a flag that takes a credential, then a space or =, like --password x, --token -x, --auth x or -p x
	flags = `(?:^|[\s"'(=])(?:--?[a-z0-9-]*(?:password|passwd|pass|pwd|token|secret|api-?key|auth|key|credentials?|cookie)|-p)(?:\s+|=)`
	// a key whose value can follow a space alone, client_secret x, private_key x, X-Auth x and Cookie x
	spaced = `(?:^|[^a-z0-9])(?:client[_-]?secret|private[_-]?key|x-auth[a-z0-9_-]*|(?:set-)?cookie)\s+`
	// an auth scheme with its value after a space, Bearer x and Negotiate x
	schemes = `\b(?:bearer|negotiate)\s+`
)

// messageKey matches where a credential starts on a line, the group that matched ends where the value starts
// the second and third are the Digest and Basic schemes, which need the value's shape after them, Digest username=x and Basic with a base64 value, as both are ordinary words too
var messageKey = regexp.MustCompile(`(?i)(` + flags + `|(?:` + longKeys + `|` + shortKeys + `)` + quote + sep + scheme + `|` + spaced + `|` + schemes + `)|(\bdigest\s+)[a-z]+=|(\bbasic\s+)[a-z0-9+/]{8,}`)

// blockScalar matches what is left after a key that starts a YAML block, | or >, with its chomping and indent indicators
var blockScalar = regexp.MustCompile(`^\s*["']?\s*(?:[|>][+-]?[0-9]?[+-]?)?\s*$`)

// base64Word matches a word that can be base64, standard or URL-safe, padded or not
var base64Word = regexp.MustCompile(`^[A-Za-z0-9+/_-]{16,}={0,2}$`)

// Message takes text from outside, like an error a cluster gave, and gives it back with each credential in it replaced by Placeholder
// a line that names a credential-like key, flag or auth scheme keeps what comes before the value and loses the rest, so a value split across words, quoted or encoded never shows
// a key whose value starts a YAML block, or is on the lines after it, loses the lines indented under it
// then each word that reads as a credential on its own, by HasCredential, or that decodes from base64 to text that holds one, is replaced
func Message(msg string) string {
	return message(msg, 2)
}

// message is Message, depth says how many times a base64 word is decoded and searched again
func message(msg string, depth int) string {
	lines := strings.Split(msg, "\n")
	out := make([]string, 0, len(lines))
	// dropping is the indent of a key whose block goes, -1 when no block does
	dropping := -1
	// going through each line
	for _, line := range lines {
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		// checking if a key's block is being dropped, if so a line indented under the key, or a blank one, goes too
		if dropping >= 0 {
			if strings.TrimSpace(line) == "" || indent > dropping {
				continue
			}
			dropping = -1
		}
		// checking if the line names a credential, if so the line keeps what comes before the value
		if m := messageKey.FindStringSubmatchIndex(line); m != nil {
			end := m[1]
			// going through the groups for the one that matched, it ends where the value starts
			for g := 1; 2*g+1 < len(m); g++ {
				if m[2*g] >= 0 {
					end = m[2*g+1]
					break
				}
			}
			// checking if nothing but a block indicator follows, if so the lines under the key are its value
			if blockScalar.MatchString(line[end:]) {
				dropping = indent
			}
			line = words(line[:end], depth) + Placeholder
		} else {
			line = words(line, depth)
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// credentialWord matches a word, for words
var credentialWord = regexp.MustCompile(`\S+`)

// words takes a line and replaces each word that reads as a credential on its own, or decodes from base64 to text with one, keeping the spaces between
func words(line string, depth int) string {
	return credentialWord.ReplaceAllStringFunc(line, func(w string) string {
		bare := strings.Trim(w, `"',;:()[]{}`)
		// checking if the word is a credential, or base64 of text that holds one
		if HasCredential(bare) || (depth > 0 && encodedCredential(bare, depth)) {
			return Placeholder
		}
		return w
	})
}

// encodedCredential tells if w decodes from base64 to text that holds a credential, like base64 of {"password":"x"}
func encodedCredential(w string, depth int) bool {
	// checking if it can be base64 at all
	if !base64Word.MatchString(w) {
		return false
	}
	// trying each base64 alphabet, padded and not
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		b, err := enc.DecodeString(w)
		// invoking printable, its defined in patterns.go
		if err != nil || !utf8.Valid(b) || !printable(string(b)) {
			continue
		}
		text := string(b)
		// checking if the decoded text holds a credential, searched as Message does
		return HasCredential(text) || message(text, depth-1) != text
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
