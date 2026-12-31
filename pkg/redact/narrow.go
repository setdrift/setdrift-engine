// the webhook patterns as they were before they judged more shapes, the narrow set scrub replaces by first
// they find fewer tokens, and where they couldnt place one a whole line was replaced, so judging by them first keeps every replacement they made, the current patterns only add to it

package redact

import (
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"
)

// narrowWebhookPatterns are, in order, the webhook patterns valuePatterns had before, the two for Slack and the two for other webhook URLs
var narrowWebhookPatterns = map[string][]valuePattern{
	"a Slack webhook URL": {
		{"a Slack webhook URL", workcount.MustCompile(`https://hooks\.slack\.com/(?:services|workflows|triggers)/T[A-Z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]{20,}`), nil},
		{"a Slack webhook URL", workcount.MustCompile(`(?:^|[^A-Za-z0-9._/-])(hooks\.slack\.com/(?:services|workflows|triggers)/T[A-Z0-9]+/[A-Za-z0-9]+/[A-Za-z0-9]{20,})`), nil},
	},
	"a webhook URL token": {
		{"a webhook URL token", workcount.MustCompile(`(?i)\bhttps?://(?:[^\s/@?#]+@)?((?:[a-z0-9-]+\.)*webhooks?(?:-[a-z0-9]+)*\.[a-z0-9.-]+|(?:[a-z0-9-]+\.)*hooks?(?:-[a-z0-9]+)*\.[a-z0-9.-]+)(?::\d{1,5})?(/[^\s?#"'<>\[\],]*)`), notInCluster},
		{"a webhook URL token", workcount.MustCompile(`(?i)(?:^|[^a-z0-9._/-])(` + makeHosts + `|hooks\.slack\.com)(?::\d{1,5})?(/[^\s?#"'<>\[\],]*)`), nil},
	},
}

// narrowLocators are the locators of the narrow set, a webhook URL's token found as before
var narrowLocators = map[string]func(m []string) (start, end int, ok bool){
	"a webhook URL token":     narrowHookPath,
	"a token in a URL's path": urlPathToken,
}

// narrowValuePatterns gives back valuePatterns with its webhook patterns replaced by narrowWebhookPatterns, in the same places
func narrowValuePatterns() []valuePattern {
	out := make([]valuePattern, 0, len(valuePatterns))
	taken := map[string]int{}
	// going through the patterns, putting the narrow one in place of each webhook pattern
	for _, p := range valuePatterns {
		// checking if its a webhook pattern, if so the next narrow one of its kind goes in its place
		if narrow, ok := narrowWebhookPatterns[p.what]; ok {
			out = append(out, narrow[taken[p.what]])
			taken[p.what]++
			continue
		}
		out = append(out, p)
	}
	return out
}

// notInCluster tells if a webhook URL's match has a host that isnt in the cluster, invoking inCluster, its defined in patterns.go
func notInCluster(m []string) bool { return !inCluster(m[1]) }

// narrowHookPath takes a webhook URL's match, its host and path, and gives back where in the path its token is, as before
// each part between slashes is split at semicolons and ampersands, what names the next part is the part up to its first semicolon, without a closing bracket
func narrowHookPath(m []string) (start, end int, ok bool) {
	// invoking lowerTokenHost to check if the host gives tokens of lower-case letters and digits, its defined in patterns.go
	host, path := m[1], m[len(m)-1]
	lower := lowerTokenHost(host)
	prev := ""
	// going through the parts between slashes, keeping where each starts
	for i := 0; i < len(path); {
		j := strings.IndexByte(path[i:], '/')
		if j < 0 {
			j = len(path) - i
		}
		part := path[i : i+j]
		// going through the pieces between semicolons and ampersands, keeping where each starts in the part
		for k, first := 0, true; k <= len(part); first = false {
			e := strings.IndexAny(part[k:], ";&")
			if e < 0 {
				e = len(part) - k
			}
			// checking if the piece ends a URL in markdown, if so the token is before the bracket
			piece := strings.TrimRight(part[k:k+e], ")")
			// checking if its the part's first piece, if not the part before doesnt name it
			before := prev
			if !first {
				before = ""
			}
			// invoking narrowHookPiece to check the piece, its defined below
			if st, en, found := narrowHookPiece(before, piece, lower); found {
				return i + k + st, i + k + en, true
			}
			k += e + 1
		}
		// checking what names the next part
		name, _, _ := strings.Cut(part, ";")
		prev = strings.ToLower(strings.TrimRight(name, ")"))
		i += j + 1
	}
	return 0, 0, false
}

// narrowHookPiece takes a piece of a webhook URL's path, the part before it and whether its host gives lower-case tokens, and gives back where in the piece its token is, as before
// the whole piece is judged, then what follows its first equals sign and its last but the padding
func narrowHookPiece(prev, piece string, lower bool) (start, end int, ok bool) {
	starts := []int{0}
	// checking if it holds an equals sign before its padding, if so what follows the first and the last is judged
	if k := strings.IndexByte(piece, '='); k >= 0 {
		starts = append(starts, k+1)
		if l := strings.LastIndexByte(strings.TrimRight(piece, "="), '='); l > k {
			starts = append(starts, l+1)
		}
	}
	// going through where each starts
	for _, st := range starts {
		v := piece[st:]
		// invoking hookToken and lowerToken to check it, theyre defined in patterns.go
		if v != "" && v != Placeholder && (hookToken(prev, v) || (lower && lowerToken(v))) {
			return st, len(piece), true
		}
	}
	return 0, 0, false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
