// says where the detector's own limits cut its reading of a value, so a caller that reports a value clean can say what it didnt read whole
// each check sits beside the limit it names and uses the same constant, so a limit raised or lowered moves both

package redact

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
)

// compressedPrefixes are the first bytes of the compressed formats the detector doesnt inflate, zstd, bzip2, xz and zip, and gzip for where it doesnt inflate that either
var compressedPrefixes = [][]byte{{0x28, 0xb5, 0x2f, 0xfd}, []byte("BZh9"), {0xfd, '7', 'z', 'X', 'Z', 0}, []byte("PK\x03\x04"), {0x1f, 0x8b, 0x08}}

// compressed tells if b starts as a compressed file does
func compressed(b []byte) bool {
	return slices.ContainsFunc(compressedPrefixes, func(m []byte) bool { return bytes.HasPrefix(b, m) })
}

// Unread takes a value parsed from JSON or YAML, or a line of text, and gives back each way the detector's limits left part of it unread, none when it read all of it
// the reasons are fixed words that name no part of the value, a Secret's data and stringData arent read into, as each of their values is listed whole
func Unread(v any) []string {
	why := map[string]bool{}
	unread(v, why)
	return slices.Sorted(maps.Keys(why))
}

// unread walks v and adds to why each reason
func unread(v any, why map[string]bool) {
	switch n := v.(type) {
	case map[string]any:
		secret := coreSecret(n)
		for k, c := range n {
			// a key is judged by runs of up to maxSpanParts of its parts
			if len(k) > 2*maxSpanParts && len(pathPart.FindAllStringIndex(k, maxSpanParts+1)) > maxSpanParts {
				why["a key of more than "+strconv.Itoa(maxSpanParts)+" parts"] = true
			}
			if secret && (k == "data" || k == "stringData") {
				continue
			}
			// a ConfigMap's binaryData is matched as its bytes are, never inflated
			if m, ok := c.(map[string]any); ok && k == "binaryData" {
				for _, e := range m {
					s, _ := e.(string)
					if b, err := base64.StdEncoding.DecodeString(s); err == nil && compressed(b) {
						why["a compressed value in binaryData, which isn't inflated"] = true
					}
				}
			}
			unread(c, why)
		}
	case []any:
		for _, c := range n {
			unread(c, why)
		}
	case string:
		unreadText(n, why)
	}
}

// unreadText adds to why each limit that cut the reading of the string s
func unreadText(s string, why map[string]bool) {
	// too short to hold anything past a limit
	if len(s) < minDecoded {
		return
	}
	// compressed bytes held as they are, as YAML's !!binary gives them
	if compressed([]byte(s)) {
		why["a compressed value, which isn't inflated"] = true
	}
	unreadEncoded(s, why)
	unreadURL(s, why)
	unreadJSON(s, why)
	unreadMatches(s, why)
}

// pastWords is what unreadEncoded says of a value with more encoded words than are decoded
var pastWords = "more than " + strconv.Itoa(maxEncodedWords) + " encoded words in one value"

// unreadEncoded adds the limits of decoding, the words past maxEncodedWords, the inflating, and the one layer of encoding thats undone
func unreadEncoded(s string, why map[string]bool) {
	words := encodedWordsUpTo(s, -1)
	for i, w := range slices.Concat([]string{s}, words) {
		// checking if its past the words the detector decodes, the whole value is the first here and isnt counted
		// once its said, the words left arent decoded, as theyre all past it too
		if i > maxEncodedWords {
			if _, _, ok := decodedText(w); ok {
				why[pastWords] = true
				break
			}
			continue
		}
		if !tokenShape.MatchString(w) {
			continue
		}
		for _, d := range decoders {
			b, ok := d.decode(w)
			if !ok || !compressed(b) {
				continue
			}
			// checking if its gzip, the one format the detector inflates, and up to maxGunzip of it
			r, err := gzip.NewReader(bytes.NewReader(b))
			if err != nil {
				why["a compressed value, which isn't inflated"] = true
				continue
			}
			out, err := io.ReadAll(io.LimitReader(r, maxGunzip+1))
			switch {
			case len(out) > maxGunzip:
				why["a value that inflates past "+strconv.Itoa(maxGunzip>>20)+" MiB"] = true
			// a stream cut short or damaged is read no further than it inflates
			case err != nil:
				why["a compressed value, which isn't inflated"] = true
			case !printable(string(out)):
				why["a compressed value that isn't text once inflated"] = true
			}
		}
		if text, _, ok := decodedText(w); ok && encodedInside(text) {
			why["a value encoded more than once"] = true
		}
	}
}

// encodedInside tells if text the detector decoded holds more that decodes, which it doesnt read
func encodedInside(text string) bool {
	for _, w := range slices.Concat([]string{strings.TrimSpace(text)}, encodedWordsUpTo(text, -1)) {
		if _, _, ok := decodedText(w); ok {
			return true
		}
	}
	return false
}

// unreadURL adds the one layer of URL encoding thats undone
func unreadURL(s string, why map[string]bool) {
	if !percentEscape.MatchString(s) {
		return
	}
	text, err := url.QueryUnescape(s)
	if err != nil || text == s {
		return
	}
	if percentEscape.MatchString(text) {
		if again, err := url.QueryUnescape(text); err == nil && again != text {
			why["a value URL-encoded more than once"] = true
		}
	}
	if encodedInside(text) {
		why["a value encoded more than once"] = true
	}
}

// unreadJSON adds the limits of JSON text, over maxJSON it isnt parsed for its names, and JSON held in one of its strings isnt parsed
func unreadJSON(s string, why map[string]bool) {
	if !jsonNames(s) {
		return
	}
	if len(s) > maxJSON {
		why["JSON text over "+strconv.Itoa(maxJSON>>20)+" MiB"] = true
		return
	}
	var v any
	if json.Unmarshal([]byte(s), &v) != nil {
		return
	}
	var walk func(any)
	walk = func(n any) {
		switch c := n.(type) {
		case map[string]any:
			for _, e := range c {
				walk(e)
			}
		case []any:
			for _, e := range c {
				walk(e)
			}
		case string:
			if jsonNames(c) && json.Valid([]byte(c)) {
				why["JSON text inside JSON text"] = true
			}
		}
	}
	walk(v)
}

// jsonNames tells if s could be a JSON object or list holding a secret-like name, as jsonWhy tells before parsing it
func jsonNames(s string) bool {
	t := strings.TrimSpace(s)
	if len(t) < 2 || (t[0] != '{' && t[0] != '[') {
		return false
	}
	lower := strings.ToLower(t)
	return slices.ContainsFunc(nameWords, func(w string) bool { return strings.Contains(lower, w) })
}

// limitedPattern is a pattern whose matches are checked only up to limit, its gate, and the fewest bytes limit+1 of its matches take
type limitedPattern struct {
	re      *regexp.Regexp
	limit   int
	gate    *kindGate
	pastLen int
}

// limitedPatterns are the current patterns with a limit on their matches and no locator, the ones unreadMatches checks, listed once
var limitedPatterns = func() []limitedPattern {
	var out []limitedPattern
	for i, p := range currentSet.patterns {
		limit := matchLimit(p)
		if limit < 0 || currentSet.locators[p.what] != nil {
			continue
		}
		// matches dont overlap, so a value shorter than limit+1 of the shortest match cant hold more than limit
		out = append(out, limitedPattern{re: p.re, limit: limit, gate: &currentSet.gates[i], pastLen: (limit + 1) * minMatchLen(p.re)})
	}
	return out
}()

// minMatchLen takes a pattern and gives back the fewest bytes a match of it can take, 0 when it cant tell
func minMatchLen(re *regexp.Regexp) int {
	r, err := syntax.Parse(re.String(), syntax.Perl)
	if err != nil {
		return 0
	}
	return minLen(r.Simplify())
}

// minLen gives back the fewest bytes a match of r can take, each rune counted as one byte, as a rune is at least one
func minLen(r *syntax.Regexp) int {
	switch r.Op {
	case syntax.OpLiteral:
		return len(r.Rune)
	case syntax.OpCharClass, syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 1
	case syntax.OpCapture, syntax.OpPlus:
		return minLen(r.Sub[0])
	case syntax.OpRepeat:
		return r.Min * minLen(r.Sub[0])
	case syntax.OpConcat:
		n := 0
		for _, s := range r.Sub {
			n += minLen(s)
		}
		return n
	case syntax.OpAlternate:
		n := -1
		for _, s := range r.Sub {
			if m := minLen(s); n < 0 || m < n {
				n = m
			}
		}
		return max(n, 0)
	}
	// empty, a star, a quest, and the assertions like ^ and \b take nothing
	return 0
}

// unreadMatches adds the limits of the pattern search, the matches of a pattern past matchLimit, and the URLs inside one run past maxResumeTries
// a value too short to hold more than a limit is passed over without being lowered or searched, as most are
func unreadMatches(s string, why map[string]bool) {
	var lower string
	// checking for a run with no space in it holding more URLs than are tried, each takes at least the 3 bytes of ://
	if len(s) > 3*maxResumeTries {
		lower = strings.ToLower(s)
		if strings.Count(lower, "://")+strings.Count(lower, "%3a%2f%2f") > maxResumeTries {
			for _, run := range strings.Fields(lower) {
				if strings.Count(run, "://")+strings.Count(run, "%3a%2f%2f") > maxResumeTries {
					why["more than "+strconv.Itoa(maxResumeTries)+" URLs in one value"] = true
					break
				}
			}
		}
	}
	var present []bool
	for _, p := range limitedPatterns {
		if len(s) < p.pastLen {
			continue
		}
		// the value is lowered and its keywords found only once a pattern could be past its limit
		if present == nil {
			if lower == "" {
				lower = strings.ToLower(s)
			}
			present = presentKeywords(lower)
		}
		if !p.gate.mayMatch(lower, present) {
			continue
		}
		if len(p.re.FindAllStringIndex(s, p.limit+1)) > p.limit && matchValue(s) == "" {
			why["more than "+strconv.Itoa(p.limit)+" matches of one pattern in a value"] = true
			return
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
