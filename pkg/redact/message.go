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
	// a key name that holds a credential, a longer name can end with it, like db_password, apiToken, client_secret or Azure's AccountKey
	longKeys = `[a-z0-9_.-]*(?:password|passwd|passphrase|secret|token|api[_-]?key|private[_-]?key|access[_-]?key|account[_-]?key|authorization|credentials?|cookie)`
	// a short key name, only on its own or after punctuation, like data.key or X-Auth-Token, as it can end an ordinary word
	shortKeys = `(?:^|[^a-z0-9])(?:key|pass|pwd|auth|x-auth[a-z0-9_-]*|session)`
	// a quote around the key, plain, escaped once or more as \" or \u0022, URL-encoded once or twice as %22 or %2522, or an HTML entity
	quote = `(?:\\*["']|\\+u00(?:22|27)|%(?:25)*2[27]|&(?:quot|apos|#34|#39|#x22|#x27);)?`
	// a space, plain or URL-encoded once or twice
	space = `(?:\s|%(?:25)*20|\+)`
	// what parts a key from its value, = or :, fullwidth too, URL-encoded once or twice, escaped as \u003a, or an HTML entity, with the spaces around it
	sep = space + `*(?:=|:|：|＝|%(?:25)*3[ad]|\\+u003[ad]|&#(?:58|61|x3a|x3d);)` + space + `*` + quote + space + `*`
	// an auth scheme after the key, so its kept and the value after it goes
	scheme = `(?:(?:bearer|basic|token|negotiate|digest)` + space + `+)?`
	// a flag that takes a credential, then a space or =, like --password x, --token -x, --auth x or -p x, or mysql's -p with the value right after it, -px
	flags = `(?:^|[\s"'(=])(?:--?[a-z0-9-]*(?:password|passwd|pass|pwd|token|secret|api-?key|auth|key|credentials?|cookie)|-p)(?:\s+|=)|(?:^|\s)-p`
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
// all of it is judged again with its escapes undone, by everyEncoding, its defined in unescape.go
func Message(msg string) string {
	return everyEncoding(msg, plainMessage)
}

// plainMessage is Message of text as it is written
// a URL signature's key takes its value too, by signedKey, its defined in keptwords.go
func plainMessage(msg string) string {
	return signedKey.ReplaceAllString(message(msg, 2), "${1}"+Placeholder)
}

// envName matches an env entry, or any name and value pair, whose name is credential-like, like {"name":"DB_PASSWORD"} or name: DB_PASSWORD, its end is where the rest of the line goes
// the group is where the name starts, so the column of the name key says which value is its own on the lines around it
// a name ending in a short key after punctuation counts too, like SSH_KEY or STRIPE_SECRET_KEY
var envName = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(\\*["']?name\\*["']?\s*[:=]\s*\\*["']?)(?:` + longKeys + `|[a-z0-9_.-]*[_.-](?:key|pass|pwd|auth))\\*["']?(?:[\s,}\]]|$)`)

// envValue matches the value key of such a pair and its value, quoted or not, the group is the key with what parts it from the value
var envValue = regexp.MustCompile(`(?i)(\\*["']?value\\*["']?\s*[:=]\s*)(?:\\*"(?:[^"\\]|\\.)*?\\*"|'[^']*'|[^\s,}\]]+)`)

// envValueLine matches a YAML line that is the value key of a pair, - value: x or value: x, the group ends where its value starts
var envValueLine = regexp.MustCompile(`(?i)^(\s*(?:-\s+)?["']?value["']?\s*:\s*)`)

// message is Message, depth says how many times a base64 word is decoded and searched again
func message(msg string, depth int) string {
	lines := strings.Split(msg, "\n")
	out := make([]string, 0, len(lines))
	// dropping is the indent of a key whose block goes, -1 when no block does, next says the first line after the key goes even when its not indented, a value on the next line
	dropping, next := -1, false
	// pairCol is the column of a credential-like pair's name key, its value key at that column on the lines after goes too, -1 when theres none
	pairCol := -1
	// going through each line
	for _, line := range lines {
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		// checking if a key's block is being dropped, if so a line indented under the key, a blank one, or the first line after the key, goes too
		if dropping >= 0 {
			blank := strings.TrimSpace(line) == ""
			if blank || indent > dropping || next {
				next = next && blank
				continue
			}
			dropping = -1
		}
		// checking if the line is the value of a credential-like pair whose name came on a line before, if so it goes, invoking valueLine, its defined below
		if pairCol >= 0 {
			if v, ok := valueLine(line, pairCol); ok {
				out = append(out, v)
				pairCol = -1
				// checking if the value is a block, or on the next line, if so those lines go too
				if blockScalar.MatchString(line[len(v)-len(Placeholder):]) {
					dropping, next = indent, true
				}
				continue
			}
			// checking if the pair ended, a line outdented or a new item, if so its value isnt looked for further
			if t := strings.TrimSpace(line); t != "" && (indent < pairCol || strings.HasPrefix(t, "-")) {
				pairCol = -1
			}
		}
		// checking if the line names a credential-like pair, if so a value on it goes, and the rest of the line after the name, and the value key around it on other lines
		if m := envName.FindStringSubmatchIndex(line); m != nil {
			col, before := m[2], line[:m[1]]
			// invoking envValue to drop a value before the name on the same line, like {"value":"x","name":"DB_PASSWORD"}
			before = envValue.ReplaceAllString(before, "${1}"+Placeholder)
			// invoking unpair for a value on the lines before, like - value: x then name: DB_PASSWORD, its defined below
			unpair(out, col)
			pairCol = col
			// checking if the name ends the line, if so theres nothing after it to drop
			if strings.TrimSpace(line[m[1]:]) == "" {
				out = append(out, words(before, depth)+line[m[1]:])
				continue
			}
			out = append(out, words(before, depth)+Placeholder)
			continue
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
			// checking if nothing but a block indicator follows, if so the lines under the key are its value, and the next line is too, a value on the line after its key
			if blockScalar.MatchString(line[end:]) {
				dropping, next = indent, true
			}
			line = words(line[:end], depth) + Placeholder
		} else {
			line = words(line, depth)
		}
		out = append(out, line)
	}
	// invoking lineShapes on what each line kept, for a credential the patterns find in it whole, like docker login -p x or token x, its defined below
	// it runs last, a cut made first would hide from the checks above the rest of a value they read as one, like a URL's password
	for i := range out {
		out[i] = lineShapes(out[i])
	}
	return strings.Join(out, "\n")
}

// maxLineShapes is how many credentials lineShapes replaces in one line, past it the rest of the line goes, failing closed
const maxLineShapes = 16

// lineShapes takes a line and gives it back with each credential the redactor's patterns find in it replaced by Placeholder, the one checker every reader shares (valueSpan in patterns.go)
// a pattern judges the whole line, so a value whose name or tool is words before it, like redis-cli -a x or IDENTIFIED BY 'x', is found as in a manifest
func lineShapes(line string) string {
	// going through each credential found, from the start of the line each time, a placeholder isnt one
	for range maxLineShapes {
		why, start, end := valueSpan(line)
		if why == "" {
			return line
		}
		line = line[:start] + Placeholder + line[end:]
	}
	// checking if one more is found, if so the rest of the line goes
	if why, start, _ := valueSpan(line); why != "" {
		return line[:start] + Placeholder
	}
	return line
}

// valueLine takes a line and the column of a credential-like pair's name key, and gives back the line with its value gone, ok when its the pair's value key
// the value key is at the name's column, or its the - that starts the item just before that column
func valueLine(line string, col int) (string, bool) {
	m := envValueLine.FindStringSubmatchIndex(line)
	// checking if its a value key
	if m == nil {
		return "", false
	}
	key := strings.TrimLeft(line[:m[3]], " \t-")
	// checking the value key is the pair's own, at the name key's column
	if m[3]-len(key) != col {
		return "", false
	}
	return line[:m[3]] + Placeholder, true
}

// unpair takes the lines already written and the column of a credential-like pair's name key, and drops the value of a value key at that column on the lines before, back to where the item starts
func unpair(out []string, col int) {
	// going back through the lines written
	for j := len(out) - 1; j >= 0; j-- {
		l := out[j]
		t := strings.TrimSpace(l)
		indent := len(l) - len(strings.TrimLeft(l, " \t"))
		// checking if its the pair's value, if so it goes
		if v, ok := valueLine(l, col); ok {
			out[j] = v
		}
		// checking if its where the item starts, or a line outdented, if so the item has no earlier lines
		if t != "" && (indent < col || strings.HasPrefix(t, "-")) {
			return
		}
	}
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
