// tests Unread at each limit, nothing said at the limit and the reason said one past it, wherever the value sits

package redact

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/racebuild"
)

// unreadGzip gzips s and encodes it as base64
func unreadGzip(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// check each limit at its edge, the value at it gives no reason and the value past it gives the one for that limit
func TestUnreadEdges(t *testing.T) {
	// checking if the race detector is on, if so its skipped, the edges are megabytes read in one goroutine
	if racebuild.On {
		t.Skip("reads megabytes in one goroutine, run without the race detector, as make test does")
	}
	b64 := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	secret := "password: Hunter2Hunter2\n"
	// words are runs that could be encoded and decode to nothing readable, then one that decodes
	words := func(n int) string { return strings.Repeat("qqqqqqqqqqqqqqqqqqqq ", n) + b64(secret) }
	jsonOf := func(n int) string {
		head, tail := `{"pad":"`, `","password":"x"}`
		return head + strings.Repeat("a", n-len(head)-len(tail)) + tail
	}
	bearers := func(n int) string { return strings.Repeat("Bearer aaaaaaaaaaaaaaaaaaaaaaaa ", n) }
	urls := func(n int) string { return strings.Repeat("a://", n) + "b" }
	key := func(n int) map[string]any { return map[string]any{strings.Repeat("a.", n-1) + "b": "acme"} }
	twice := b64(b64(secret))
	for name, c := range map[string]struct {
		at, past any
		says     string
	}{
		"words":       {words(maxEncodedWords - 1), words(maxEncodedWords), "encoded words"},
		"inflate":     {unreadGzip(strings.Repeat("a", maxGunzip)), unreadGzip(strings.Repeat("a", maxGunzip+1)), "inflates past"},
		"not text":    {unreadGzip("acme shop acme shop"), unreadGzip(strings.Repeat("\x00\x01", 40)), "isn't text once inflated"},
		"JSON":        {jsonOf(maxJSON), jsonOf(maxJSON + 1), "JSON text over"},
		"matches":     {bearers(matchLimitOf("Bearer ")), bearers(matchLimitOf("Bearer ") + 1), "matches of one pattern"},
		"URLs":        {urls(maxResumeTries), urls(maxResumeTries + 1), "URLs in one value"},
		"key parts":   {key(maxSpanParts), key(maxSpanParts + 1), "a key of more than"},
		"in a list":   {[]any{b64(secret)}, []any{twice}, "encoded more than once"},
		"in a map":    {map[string]any{"a": b64(secret)}, map[string]any{"a": twice}, "encoded more than once"},
		"URL inside":  {url.QueryEscape("a=1&blob=" + "acme shop"), url.QueryEscape("a=1&blob=" + b64(secret)), "encoded more than once"},
		"Secret data": {map[string]any{"apiVersion": "v1", "kind": "Secret", "data": map[string]any{"x": twice}}, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"x": twice}}, "encoded more than once"},
		"binaryData":  {map[string]any{"binaryData": map[string]any{"x": b64("acme shop")}}, map[string]any{"binaryData": map[string]any{"x": unreadGzip("acme shop")}}, "binaryData"},
	} {
		if got := Unread(c.at); len(got) != 0 {
			t.Errorf("%s at the limit: %q", name, got)
		}
		if got := Unread(c.past); !slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, c.says) }) {
			t.Errorf("%s past the limit: %q, want %q", name, got, c.says)
		}
	}
}

// matchLimitOf is the match limit of the current patterns, the one for a value of the word repeated
func matchLimitOf(word string) int {
	for _, p := range currentSet.patterns {
		if limit := matchLimit(p); limit > 0 && p.re.MatchString(word+"aaaaaaaaaaaaaaaaaaaaaaaa") {
			return limit
		}
	}
	return 32
}

// check that minMatchLen never gives more than the shortest match, so a value unreadMatches passes over by its length cant be past a limit
func TestMinMatchLen(t *testing.T) {
	for re, want := range map[string]int{
		`abc`:                     3,
		`a{3}b+c*`:                4,
		`(?:x|yz)\d?`:             1,
		`(?:^|[^0-9A-Za-z])(tok)`: 3,
		`(?i)bearer\s+[a-z]{20,}`: 27,
		`é`:                       1,
	} {
		if got := minMatchLen(regexp.MustCompile(re)); got != want {
			t.Errorf("%s: got %d, want %d", re, got, want)
		}
	}
	// every limited pattern's matches, in the values the edges test builds, are at least its shortest
	for _, p := range limitedPatterns {
		short := p.pastLen / (p.limit + 1)
		for _, v := range []string{strings.Repeat("Bearer aaaaaaaaaaaaaaaaaaaaaaaa ", 40), "redis://u:pw@cache ghp_abcdefghijklmnopqrstuvwxyz0123456789"} {
			for _, ix := range p.re.FindAllStringIndex(v, -1) {
				if ix[1]-ix[0] < short {
					t.Errorf("%s: a match of %d bytes, under %d", p.re, ix[1]-ix[0], short)
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
