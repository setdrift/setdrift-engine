// finds a URL whose userinfo holds a quote, ', " or a backtick, plain or encoded, wherever it sits, like a shell's splice, the collector has it alike (pkg/redact/quoted.go)

package contract

import (
	"net/url"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"
)

// quotedChar matches one character of that userinfo, any but a space, slash, < or >, or an escape but an encoded slash, once or twice, so it never runs into the path or another encoded URL
// a slash escaped or written as an entity, like \u002f or &#47;, it can run over, a match whose check fails is searched again from its userinfo when it holds what starts another URL
const quotedChar = `(?:[^\s/%<>]|%(?:[^2\s<>/%]|2[^5fF\s<>/%]|25(?:[^2\s<>/%]|2[^fF\s<>/%]|%[^2\s<>/%])))`

// quotedMark matches a quote, ', " or a backtick, plain, encoded once or encoded twice
const quotedMark = `(?:['"\x60]|%2[27]|%60|%252[27]|%2560)`

// quotedURLPattern finds a URL whose userinfo holds a quote, like 'postgres://app:<password>'"'"'<password>@db.acme.io/shop' or postgres://app:<password>"<password>@db
// the userinfo runs to its last @, plain, %40 or %2540, and the match on over the host, as the collector replaces it whole, scheme to host (quotedURL)
var quotedURLPattern = workcount.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*(?::` + slash + `{2,8}|%3[aA]%2[fF]%2[fF]|%253[aA]%252[fF]%252[fF])` + quotedChar + `*` + quotedMark + quotedChar + `*(?:@|%40|%2540)[^\s/@%?#"'<>\x60\\,;|]*`)

// quotedPrecheck tells if a string could hold such a URL, a quote or what an encoded one starts with, %2 or %60, and a colon, plain, encoded or encoded twice
func quotedPrecheck(s string) bool {
	return (strings.ContainsAny(s, "'\"`") || strings.Contains(s, "%2") || strings.Contains(s, "%60")) && (strings.Contains(s, ":") || strings.Contains(s, "%3") || strings.Contains(s, "%253"))
}

// quotedFind tells if a string holds a URL whose userinfo holds a quote and a credential, every match judged, invoking quotedURL, its defined below
func quotedFind(s string) bool {
	workcount.Add(len(s))
	if !quotedPrecheck(s) {
		return false
	}
	passed := 0
	// going through the matches, from where the last one ended, or from where the userinfo of one whose check fails and that holds what starts another URL starts, as the collector does
	for off := 0; off <= len(s); {
		ix := quotedURLPattern.FindStringIndex(s[off:])
		if ix == nil {
			return false
		}
		m := s[off+ix[0] : off+ix[1]]
		if quotedURL([]string{m}) {
			return true
		}
		// invoking quotedUserStart and nextScheme, theyre defined above and in detect.go
		if user := quotedUserStart(m); user > 0 && passed < maxPassedOver && len(m) <= maxPassedLen && nextScheme(s, off+ix[0]+user, off+ix[1]) {
			passed++
			off += ix[0] + user
			continue
		}
		off += max(ix[1], ix[0]+1)
	}
	return false
}

// quotedSchemeEnd matches what ends a URL's scheme, a colon and its slashes in any form slash takes, or both encoded once or twice
var quotedSchemeEnd = workcount.MustCompile(`^(?::` + slash + `{2,8}|%3[aA]%2[fF]%2[fF]|%253[aA]%252[fF]%252[fF])`)

// quotedURL tells if a match of quotedURLPattern holds a credential, its userinfo decoded, quotes and backslashes taken out, judged as a password after its first colon or, without one, as a token
// a quote, a run of what splits fields then a quote, like the ',' of ['redis://cache:6379','admin<at>acme.io'], is a list or map, not a userinfo, invoking quotedFields, its defined below
func quotedURL(m []string) bool {
	u, ok := quotedUserinfo(m[0])
	if !ok || quotedFields(u) {
		return false
	}
	user, p, found := strings.Cut(u, ":")
	if !found {
		return tokenUser(unquote(user))
	}
	p = unquote(p)
	return p != "" && p != marker && !reference(p) && !portPath.MatchString(p)
}

// quotedUserinfo takes a match of quotedURLPattern and gives back its userinfo, decoded up to twice, from after the scheme's slashes to its last @
func quotedUserinfo(s string) (string, bool) {
	// invoking quotedUserStart to find where the userinfo starts, its defined below
	start := quotedUserStart(s)
	if start < 0 {
		return "", false
	}
	s = s[start:]
	// finding the last @, plain or encoded, the host after it holds none
	at := max(strings.LastIndexByte(s, '@'), strings.LastIndex(s, "%40"), strings.LastIndex(s, "%2540"))
	if at < 0 {
		return "", false
	}
	u := s[:at]
	// decoding it up to twice, a part that doesnt decode is judged as it is
	for range 2 {
		if d, err := url.PathUnescape(u); err == nil {
			u = d
		}
	}
	return u, true
}

// quotedUserStart takes a match of quotedURLPattern and gives back where its userinfo starts, after the scheme's slashes, -1 when it cant tell
func quotedUserStart(s string) int {
	i := strings.IndexFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '.' || r == '-')
	})
	if i < 0 {
		return -1
	}
	end := quotedSchemeEnd.FindStringIndex(s[i:])
	if end == nil {
		return -1
	}
	return i + end[1]
}

// unquote takes a part of a userinfo and gives it back without its quotes and backslashes, a shell's or a JSON string's, so 'pw'"'"'Z7 and pw\"Z7 are judged as pw'Z7 or pwZ7
func unquote(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\'' || r == '"' || r == '`' || r == '\\' {
			return -1
		}
		return r
	}, s)
}

// quotedFields tells if a userinfo holds a quote alone, a run of what splits fields, a comma, colon, semicolon, +, |, =, &, bracket, brace or parenthesis, then a quote alone
// alone means not doubled, as YAML writes one inside single quotes, nor after a backslash, so q”,”Z7 and q\",\"Z7 are a password, and ',' and ":" a list's or map's quotes
func quotedFields(u string) bool {
	workcount.Add(len(u))
	// going through each quote alone, checking if a run of what splits fields then a quote alone follows
	for i := 0; i < len(u); i++ {
		if !quoteAlone(u, i) {
			continue
		}
		j := i + 1
		for j < len(u) && strings.IndexByte(",:;+|=&()[]{}", u[j]) >= 0 {
			j++
		}
		if j > i+1 && quoteAlone(u, j) {
			return true
		}
	}
	return false
}

// quoteAlone tells if a string has a quote at a place thats neither doubled nor after a backslash
func quoteAlone(s string, i int) bool {
	if i >= len(s) || strings.IndexByte("'\"`", s[i]) < 0 {
		return false
	}
	return (i == 0 || s[i-1] != s[i] && s[i-1] != '\\') && (i+1 == len(s) || s[i+1] != s[i])
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
