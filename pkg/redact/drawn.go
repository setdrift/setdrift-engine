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
	// invoking camelName and namedWithID to keep words in camel case and a name with a generated id in it, theyre defined below
	if camelName(seg) || namedWithID(seg) {
		return false
	}
	gap := float64(minWordGap)
	if strings.Trim(seg, "abcdefghijklmnopqrstuvwxyz") == "" {
		gap = minLetterGap
	}
	return wordBits(seg)-random >= gap
}

// nameKey tells if a key holds the name of a Kubernetes object, its own or one it refers to, name, as in metadata.name, configMapRef.name or configMap.name, or a key ending in Name, like secretName, claimName or serviceAccountName
// a restore needs those names as written, so the drawn rule never hides one, the mix of characters still does as on main
func nameKey(k string) bool {
	return k == "name" || len(k) > len("Name") && strings.HasSuffix(k, "Name")
}

// drawnOnly tells if why, judge's verdict on s, is the drawn rule's alone, a random-looking value whole that the mix of characters and the short token check dont take for one
// any other verdict, a pattern, a decoded secret or a token inside the value, stands
func drawnOnly(s, why string) bool {
	// invoking shortToken, randomLooking and mixedRandomLooking, theyre defined in entropy.go
	return why == "a random-looking value" && !shortToken(s) && randomLooking(s) && !mixedRandomLooking(s)
}

// generatedSuffix matches the id Kubernetes and its tools add to a name, 5 to 10 of the consonants and digits of k8s.io/apimachinery's rand.SafeEncodeString,
// as generateName, a pod template hash, kustomize's configMapGenerator and Helm do, like the bk7h9gf5cm of myApp-envConfig-bk7h9gf5cm
var generatedSuffix = regexp.MustCompile(`^[bcdfghjklmnpqrstvwxz2456789]{5,10}$`)

// namedWithID tells if a run joined by dashes, underscores or slashes is a name with a generated id as one or more of its pieces, a hex id like a cloud's, digits, or generatedSuffix with a digit,
// and the rest of it reads as words, k8s-azure-lb_allow_IPv4_<hex> or grafanaDashboards-k4t9h2m7bc, a name a person or a cloud gave an object
// a random base64url token holds a piece like that about 1 in 2,000 times, and the rest of it reads as random, so its still judged
func namedWithID(seg string) bool {
	if !strings.ContainsAny(seg, "-_/") {
		return false
	}
	var rest []string
	ids := 0
	// going through the pieces, an id is left out of the rest
	for _, p := range strings.FieldsFunc(seg, func(r rune) bool { return r == '-' || r == '_' || r == '/' }) {
		switch {
		case len(p) >= 8 && strings.Trim(p, "0123456789abcdef") == "" && strings.ContainsAny(p, "0123456789"),
			len(p) >= 8 && strings.Trim(p, "0123456789ABCDEF") == "" && strings.ContainsAny(p, "0123456789"),
			strings.Trim(p, "0123456789") == "",
			generatedSuffix.MatchString(p) && strings.ContainsAny(p, "0123456789"):
			ids++
		default:
			rest = append(rest, p)
		}
	}
	if ids == 0 {
		return false
	}
	if len(rest) == 0 {
		return true
	}
	// invoking wordGap, its defined below
	return wordGap(strings.Join(rest, "-")) < minWordGap
}

// wordGap is how many bits more the word model needs for a run than a random draw from its alphabet, or a large gap for a run with a character no token alphabet has
func wordGap(seg string) float64 {
	random, ok := alphabetBits(seg)
	if !ok {
		return math.Inf(1)
	}
	// invoking camelName, its defined below
	if camelName(seg) {
		return 0
	}
	return wordBits(seg) - random
}

// the limits a run must pass to be words in camel case, measured in drawn_test.go
const (
	// maxCamelGap is the most bits more than a random draw the word model may need for a camel name's words, its acronyms left out, a name reads as well as a draw or better, AmazonWorkerNodePolicy needs about 10 less
	// a random token in both cases of 22 letters needs about 50 more, and its words are one or two letters
	maxCamelGap = 0
	// maxAcronym is the longest run of capitals counted as one acronym, like EUVMSS or HTTPS, a longer run is likelier drawn
	maxAcronym = 6
	// minCamelWord is the fewest letters a word of camel case has on average, a random token in both cases changes case about every second letter
	minCamelWord = 3
)

// camelName tells if a run of letters and digits is words in camel or Pascal case with acronyms in capitals, like prodEUVMSSFlexNodePoolXLarge, three words or more,
// the words read as words to the word model with the acronyms left out, acronyms are at most maxAcronym long and a third of the letters, and numbers are short, like the 4 of IPv4
// the word model costs an acronym by its letter pairs as if it were a word, EUVMSS costs 21 bits more than a draw, so a name with one isnt kept by the gap alone
func camelName(seg string) bool {
	if !strings.ContainsAny(seg, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") || !strings.ContainsAny(seg, "abcdefghijklmnopqrstuvwxyz") {
		return false
	}
	var spelled strings.Builder
	words, acronym, letters := 0, 0, 0
	// going through the run a word, an acronym or a number at a time
	for i := 0; i < len(seg); {
		j := i
		switch c := seg[i]; {
		case '0' <= c && c <= '9':
			// a number of up to 4 digits isnt a word
			for j < len(seg) && '0' <= seg[j] && seg[j] <= '9' {
				j++
			}
			if j-i > 4 {
				return false
			}
		case 'A' <= c && c <= 'Z':
			for j < len(seg) && 'A' <= seg[j] && seg[j] <= 'Z' {
				j++
			}
			// a run of capitals before a lower-case letter gives its last capital to the word that follows, the X of XLarge is an acronym and Large a word
			if j < len(seg) && 'a' <= seg[j] && seg[j] <= 'z' {
				j--
			}
			if j-i > maxAcronym {
				return false
			}
			if j > i {
				acronym, letters, words = acronym+j-i, letters+j-i, words+1
				break
			}
			// a capital and the lower-case letters after it, a word
			for j++; j < len(seg) && 'a' <= seg[j] && seg[j] <= 'z'; j++ {
			}
			spelled.WriteString(seg[i:j])
			letters, words = letters+j-i, words+1
		case 'a' <= c && c <= 'z':
			for j < len(seg) && 'a' <= seg[j] && seg[j] <= 'z' {
				j++
			}
			spelled.WriteString(seg[i:j])
			letters, words = letters+j-i, words+1
		default:
			return false
		}
		i = j
	}
	if words < 3 || acronym*3 > letters || letters < minCamelWord*words || spelled.Len() == 0 {
		return false
	}
	random, _ := alphabetBits(spelled.String())
	return wordBits(spelled.String())-random <= maxCamelGap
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
