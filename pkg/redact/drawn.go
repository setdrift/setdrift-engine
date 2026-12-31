// tells if a token reads as drawn at random from its alphabet rather than spelled from words, whatever characters it happens to hold
// a random token of base64, base62, base32 or lower-case letters and digits can lack a digit, a case or a symbol by chance, about 1 in 250 base64 tokens of 32 have no digit
// so the mix of characters cant be what tells it from words, the letter pairs can, words follow the pairs of web2 and Kubernetes' names (wordmodel.go), a random token doesnt
// its the likelihood ratio of the two, the bits the word model needs for the token minus the bits a random draw from its alphabet needs, as gibberish detectors like detect-secrets' measure it

package redact

import (
	"math"
	"regexp"
	"strings"
)

// the limits a token must pass to count as drawn at random, measured in drawn_test.go
const (
	// minWordGap is how many bits more the word model needs than a random draw, names in camel case like KubePdbNotEnoughHealthyPods need up to about 8 more, a random base62 token of 22 about 60
	minWordGap = 20
	// minLetterGap is minWordGap for a run of lower-case letters alone, words run together the most often, like a URL's text with its symbols taken out, xyxacmeexampleimgsrcx needs 35 more
	// a random token of lower-case letters and digits of 32 holds no digit about 1 in 30,000 times, and about 1 in 100 of those needs less than this
	minLetterGap = 60
	// minDrawnEntropy is the Shannon entropy per character a drawn token needs, a random one of 20 or more has about 3.8, a run of one or two letters repeated, like XXXXXXXXXXXXXXXXXXXXXXXX, which the word model finds unlikely, has less
	minDrawnEntropy = 3.0
)

var (
	// ulidTail matches a ULID at the end of a run, alone or after a prefix like req_, Crockford base32 whose time starts 01 until the year 3084, which names a request or an object rather than holding a secret
	ulidTail = regexp.MustCompile(`(?:^|[-_/])01[0-9A-HJKMNP-TV-Z]{24}$`)
	// namedHex matches hex after a short word, like sha256 and a digest with the colon taken out, which a URL's judge does
	namedHex = regexp.MustCompile(`^[A-Za-z]{1,8}[0-9a-fA-F]{16,}$`)
	// duration matches a Go duration, like 15m or 1h30m, a list of them run together, like now10s30s1m5m, is mostly durations
	duration = regexp.MustCompile(`[0-9]+(?:ns|us|ms|s|m|h|d)`)
)

// the word model's costs in bits of what joins letters, digits and joiners, the letters themselves cost what pairCost says
const (
	// newWord is a capital after a lower-case letter, a camel-case name starts a word about every eight letters
	newWord = 3.0
	// sameCase is a lower-case letter after a lower-case letter, inside a word
	sameCase = 0.2
	// otherCase is a lower-case letter after a capital, or a capital after a capital, as in Worker or EKS
	otherCase = 1.0
	// firstCase is the case of a word's first letter
	firstCase = 1.0
	// digitAfterLetter is a digit right after a word, like the 2 of http2
	digitAfterLetter = 4.6
	// digitAfterDigit is a digit after a digit, a number goes on
	digitAfterDigit = 1.0
	// letterAfterDigit is a word starting right after a number
	letterAfterDigit = 1.2
	// digitValue is which digit it is
	digitValue = 3.3
	// joiner is a dash, an underscore or a slash between words, like kube-system, max_connections or /etc/shop
	joiner = 3.3
	// plus is a plus between words, rarer than the other joiners
	plus = 6.6
)

// drawnAtRandom takes a run of a value and tells if it reads as drawn at random from its alphabet rather than spelled from words
// hex, like a digest, a UUID or a hash in a name, digits alone, a ULID and a constant's name in capitals and underscores are left to the other checks, which keep them
// so is a list of durations, the start of a certificate or key in base64, and a run in lower case with a dash, an underscore or a slash in it, a Kubernetes name like shop-api-6d4cf56db6-x7v2k, a setting or a path, a random token has capitals or no joiner
func drawnAtRandom(seg string) bool {
	if len(seg) < minRandomLength || strings.Trim(seg, "0123456789abcdefABCDEF-") == "" || strings.Trim(seg, "0123456789") == "" || constantWords.MatchString(seg) ||
		strings.ContainsAny(seg, "-_/") && !strings.ContainsAny(seg, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") || ulidTail.MatchString(seg) || namedHex.MatchString(seg) || durations(seg) || derBase64(seg) {
		return false
	}
	// invoking alphabetBits, ascending, entropy and wordBits, theyre defined below and in entropy.go
	random, ok := alphabetBits(seg)
	if !ok || ascending(seg) || repeating(seg) || entropy(seg) < minDrawnEntropy {
		return false
	}
	gap := float64(minWordGap)
	if strings.Trim(seg, "abcdefghijklmnopqrstuvwxyz") == "" {
		gap = minLetterGap
	}
	return wordBits(seg)-random >= gap
}

// derBase64 tells if a run starts as the base64 of DER does, MII or MIG, a sequence of a certificate or a key, which the public and key checks judge, a random base64 draw starts so about 1 in 130,000 times
// like the start of a certificate cut short, MIIBszCCAVmgAwIBAgIUQ
// base64 has both cases, so a run in one case, like base32, isnt taken for it
func derBase64(seg string) bool {
	return (strings.HasPrefix(seg, "MII") || strings.HasPrefix(seg, "MIG")) && strings.ContainsAny(seg[3:], "abcdefghijklmnopqrstuvwxyz")
}

// repeating tells if a run repeats its three-character pieces more than once every 8 characters, like DNSgrDNSeuDNSeduDNSorg, a list of one name, a random run of 56 repeats one about 1 in 20 times
func repeating(seg string) bool {
	seen := make(map[string]bool, len(seg))
	n := 0
	// counting the pieces seen before
	for i := 0; i+3 <= len(seg); i++ {
		if seen[seg[i:i+3]] {
			n++
		}
		seen[seg[i:i+3]] = true
	}
	return n*8 > len(seg)
}

// durations tells if two thirds of a run or more is Go durations, which a list of them run together is, a random run of letters and digits rarely is
func durations(seg string) bool {
	n := 0
	// adding up the durations' lengths
	for _, d := range duration.FindAllString(seg, -1) {
		n += len(d)
	}
	return n*3 >= len(seg)*2
}

// alphabetBits takes a run and gives back the bits a random draw of it from its alphabet needs, base64 when it holds a symbol, base62 when it holds both cases, base32 or base36 in one case
// ok is false when it holds a character no token alphabet has
func alphabetBits(seg string) (bits float64, ok bool) {
	var upper, lower, symbol, outside32 bool
	// going through the bytes, marking each kind seen, and a digit base32 doesnt have
	for i := 0; i < len(seg); i++ {
		switch c := seg[i]; {
		case 'A' <= c && c <= 'Z':
			upper = true
		case 'a' <= c && c <= 'z':
			lower = true
		case '0' <= c && c <= '9':
			outside32 = outside32 || c < '2' || c > '7'
		case c == '+' || c == '/' || c == '-' || c == '_':
			symbol = true
		default:
			return 0, false
		}
	}
	size := 36.0
	switch {
	case symbol:
		size = 64
	case upper && lower:
		size = 62
	case upper && !outside32:
		size = 32
	}
	return float64(len(seg)) * math.Log2(size), true
}

// ascending tells if half a run's characters or more come right after the one before them, like abcdefghijklmnopqrstuvwxyz0123456789, an alphabet written out, not a draw from it
func ascending(seg string) bool {
	n := 0
	// counting the characters that follow the one before them
	for i := 1; i < len(seg); i++ {
		if seg[i] == seg[i-1]+1 {
			n++
		}
	}
	return n*2 >= len(seg)
}

// wordBits takes a run of letters, digits and joiners and gives back the bits the word model needs for it, a word costs what its letter pairs cost (pairCost in wordmodel.go)
// a run in one case pays nothing for its case, so a word in capitals costs what it does in lower case
func wordBits(seg string) float64 {
	mixed := strings.ContainsAny(seg, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") && strings.ContainsAny(seg, "abcdefghijklmnopqrstuvwxyz")
	// caseBits is the cost of a case, nothing in a run of one case
	caseBits := func(b float64) float64 {
		if mixed {
			return b
		}
		return 0
	}
	// pair is the cost in bits of letter b after letter a, start is a word's start or end
	const start = 26
	pair := func(a, b int) float64 { return float64(pairCost[a][b]) / 10 }
	bits, prev, kind, upper := 0.0, start, byte(0), false
	// going through the bytes, kind is what the last was, l a letter, d a digit, j a joiner, 0 nothing yet
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z':
			u, l := c <= 'Z', int(c|0x20-'a')
			switch {
			case kind == 'l' && u && !upper:
				bits += newWord + pair(prev, start) + pair(start, l) + caseBits(firstCase)
			case kind == 'l' && !u && !upper:
				bits += pair(prev, l) + caseBits(sameCase)
			case kind == 'l':
				bits += pair(prev, l) + caseBits(otherCase)
			case kind == 'd':
				bits += letterAfterDigit + pair(start, l) + caseBits(firstCase)
			default:
				bits += pair(start, l) + caseBits(firstCase)
			}
			prev, kind, upper = l, 'l', u
		case '0' <= c && c <= '9':
			switch kind {
			case 'l':
				bits += pair(prev, start) + digitAfterLetter
			case 'd':
				bits += digitAfterDigit
			}
			bits += digitValue
			kind = 'd'
		default:
			if kind == 'l' {
				bits += pair(prev, start)
			}
			if c == '+' {
				bits += plus
			} else {
				bits += joiner
			}
			kind = 'j'
		}
	}
	if kind == 'l' {
		bits += pair(prev, start)
	}
	return bits
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
