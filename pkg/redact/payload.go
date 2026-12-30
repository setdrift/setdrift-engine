// judges a config file held in a value, an ini, properties, toml or env file, or YAML or JSON, a line and a key at a time, by the rules a top-level key and value are judged by
// a secret under a neutral key, like greeting = <token> in a settings.ini, is a value like any other, so its judged as a ConfigMap's own greeting would be
// it fails closed, a line that isnt key and value, a section, a comment or a flow of JSON, has each of its words judged as a value with no name to go on

package redact

import (
	"regexp"
	"strings"
)

var (
	// innerAssign matches a line of a config file that sets a key, key = x, key: x, "key": "x", export KEY=x, its groups are what comes before the key, the key, the separator and the value, and what ends the line
	innerAssign = regexp.MustCompile(`^(\s*(?:export\s+|-\s+)?["']?)([A-Za-z0-9_][A-Za-z0-9_.\-/]*)(["']?\s*[:=]\s*)(.*?)(\s*,?\s*)$`)
	// pemBegin matches the line a PEM block starts with, its group is the block's type
	pemBegin = regexp.MustCompile(`-----BEGIN ([A-Z0-9 ]+)-----`)
)

// publicPEM are the PEM blocks that hold nothing secret, a certificate, a request for one, a revocation list and a public key, every other block is judged, failing closed
var publicPEM = map[string]bool{"CERTIFICATE": true, "TRUSTED CERTIFICATE": true, "CERTIFICATE REQUEST": true, "NEW CERTIFICATE REQUEST": true, "X509 CRL": true, "PUBLIC KEY": true, "RSA PUBLIC KEY": true}

// holdsPayload tells if a value could be a config file, more than one line, or JSON or a YAML flow on one
func holdsPayload(s string) bool {
	t := strings.TrimSpace(s)
	return strings.Contains(t, "\n") || strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")
}

// payloadSecrets takes a value that holds a config file and gives it back with each secret in it as Placeholder, and why the first was taken for one, empty when none was
// each line that sets a key has its value judged whole, and every word of every line is judged with no name to go on, as a top-level value under a neutral key is, so a line no shape reads is judged too
// a secret-like key's value was judged with the whole file by its name before this (assignedSecret in assign.go), and the lines of a certificate or a public key are kept (publicPEM)
func payloadSecrets(s string) (out, why string) {
	lines := strings.Split(s, "\n")
	inPublic := false
	for i, line := range lines {
		// checking if its in a certificate or a public key, which is public, if so its kept, a private key is scrub's (privateKeyBlock in scrub.go)
		if strings.Contains(line, "-----BEGIN ") {
			if pem := pemBegin.FindStringSubmatch(line); pem != nil {
				inPublic = publicPEM[pem[1]]
			}
		}
		if inPublic {
			if strings.Contains(line, "-----END ") {
				inPublic = false
			}
			continue
		}
		// checking if it sets a key, if so its value is judged whole as a value, a secret-like key's was judged with the rest of the file already (assignedSecret in assign.go)
		// invoking spacedAssign, which skips the lines whose value is one word the words below judge, its defined below
		if m := spacedAssign(line); m != nil {
			v := m[4]
			q := ""
			// checking if the value is quoted, if so the quotes are kept around the placeholder
			if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
				q, v = v[:1], v[1:len(v)-1]
			}
			// a value of one word is judged with the words below
			if v != "" && v != Placeholder && strings.ContainsAny(v, " \t") && !strings.ContainsAny(v[:1], "{[|>&*!#") {
				if w := innerWhy(v); w != "" {
					why = firstWhy(why, w)
					line = m[1] + m[2] + m[3] + q + Placeholder + q + m[5]
				}
			}
		}
		// invoking judgeWords to judge each word of the line as a value with no name, its defined below
		var w string
		line, w = judgeWords(line)
		why = firstWhy(why, w)
		lines[i] = line
	}
	if why == "" {
		return s, ""
	}
	return strings.Join(lines, "\n"), why
}

// spacedAssign gives back innerAssign's groups for a line whose value could be more than one word, nil for any other line
func spacedAssign(line string) []string {
	if !spacedValue(line) {
		return nil
	}
	return innerAssign.FindStringSubmatch(line)
}

// spacedValue tells if a line has a space or a tab after its first = or :, so a value of more than one word could follow
func spacedValue(line string) bool {
	i := strings.IndexAny(line, "=:")
	return i >= 0 && strings.TrimSpace(line[i+1:]) != "" && strings.ContainsAny(strings.TrimSpace(line[i+1:]), " \t")
}

// minPayloadWord is the shortest word judgeWords judges, no random token or encoded credential is shorter
const minPayloadWord = 16

// payloadBreak tells if a byte ends a word judgeWords judges, a space, a quote, a bracket, a comma, a semicolon or =
func payloadBreak(c byte) bool {
	return c <= ' ' || strings.IndexByte(`"'<>(){}[],;=`, c) >= 0
}

// judgeWords takes a line and gives it back with each word of minPayloadWord or more that innerWhy takes for a secret as Placeholder, and why the first was
func judgeWords(line string) (string, string) {
	var b strings.Builder
	why := ""
	last := 0
	for i := 0; i < len(line); {
		if payloadBreak(line[i]) {
			i++
			continue
		}
		j := i
		for j < len(line) && !payloadBreak(line[j]) {
			j++
		}
		// checking if its long enough to judge and isnt a placeholder, if so its judged, invoking innerWhy, its defined below
		if w := line[i:j]; j-i >= minPayloadWord && !strings.Contains(w, Placeholder) {
			if r := innerWhy(w); r != "" {
				why = firstWhy(why, r)
				b.WriteString(line[last:i])
				b.WriteString(Placeholder)
				last = j
			}
		}
		i = j
	}
	if last == 0 {
		return line, why
	}
	b.WriteString(line[last:])
	return b.String(), why
}

// innerWhy takes a value inside a config file and tells why its a secret with no name to go on, or empty when it isnt one
// its judge without the credential patterns and the assignment check, which judged the whole file before payloadSecrets, a random token or a credential once decoded
func innerWhy(v string) string {
	// invoking randomLooking and judgeDecodedRest, theyre defined in entropy.go and assign.go
	if randomLooking(v) {
		return "a random-looking value"
	}
	return judgeDecodedRest(nil, v)
}

// firstWhy gives back the reason found first, so a value's finding names the first secret in it
func firstWhy(have, next string) string {
	if have != "" {
		return have
	}
	return next
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
