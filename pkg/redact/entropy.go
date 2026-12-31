// tells if a value under a name that says nothing looks like a random credential, a long token of mixed letters and digits with high entropy
// ordinary random-looking config is left alone, hex hashes and digests, UUIDs, URLs and paths, base64 of text like a certificate, and dotted or dashed names

package redact

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

// the limits a value must pass to count as random, tuned against testdata/corpus and the non-secret half of testdata/credentials.txt
const (
	// minRandomLength is the shortest value judged, shorter ones are too likely to be ordinary words or ids
	minRandomLength = 20
	// minShortToken is the shortest whole value judged as a random token, one under minRandomLength needs nearly every character different (random) and no word in it (shortToken)
	minShortToken = 16
	// minEntropy is the Shannon entropy per character a value needs, random base62 of 20 characters gives about 4, an English word about 3
	minEntropy = 3.7
	// minLongSegment is the length of the longest run between separators a value needs, so dashed and dotted names, made of short words, dont count
	minLongSegment = 16
)

var (
	// tokenShape matches a single word in the characters tokens are made of, a value with spaces, quotes or braces is text, not a token
	tokenShape = regexp.MustCompile(`^[A-Za-z0-9+/=_.~:-]+$`)
	// hexOnly matches a hash or digest in hex, with an optional algorithm prefix like sha256:, which Helm checksums, image digests and git commits are
	hexOnly = regexp.MustCompile(`^(?:[a-z0-9]+[:-])?[0-9a-fA-F]+$`)
	// integrity matches a subresource integrity hash, sha512- then base64, like npm lockfiles hold
	integrity = regexp.MustCompile(`^sha(?:1|256|384|512)-[A-Za-z0-9+/]+=*$`)
	// uuid matches a UUID anywhere in a value, like pvc-<uuid>, which names an object rather than holding a secret
	uuid = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	// hostPath matches a host, a port and a path with no scheme, like orders:8080/actuator/health/liveness, which a probe or wget reads
	hostPath = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?:\d{1,5}(?:/[a-z0-9._~%-]*)*$`)
	// multiaddr matches a libp2p address, /ip4/10.0.0.1/tcp/3919/p2p/<peer id>, its peer id is the hash of a public key
	multiaddr = regexp.MustCompile(`^/(?:ip4|ip6|dns|dns4|dns6|dnsaddr)/[^/]+/(?:tcp|udp)/\d+(?:/[a-z0-9-]+)*/(?:p2p|ipfs)/[1-9A-HJ-NP-Za-km-z]+$`)
	// constantWords matches words in capitals joined by underscores, like TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, a constant's name rather than a token
	constantWords = regexp.MustCompile(`^[A-Z0-9]{1,10}(?:_[A-Z0-9]{1,10}){2,}$`)
	// flagValue matches a flag set on the command line, --tls-cert-base64=x, its second group is the value
	flagValue = regexp.MustCompile(`^--?([A-Za-z][A-Za-z0-9_.-]*)=(.+)$`)
	// detachedJWS matches a JSON web signature with its payload left out, like the jws-kubeconfig keys Kubernetes writes in kube-public's cluster-info, public by design
	detachedJWS = regexp.MustCompile(`^eyJ[A-Za-z0-9_-]+\.\.[A-Za-z0-9_-]+$`)
	// separators split a value into the runs minLongSegment measures
	// an equals sign is one too, so the flag --tls-min-version=VersionTLS13 is judged by its parts, and base64 padding at the end leaves the token whole
	separators = regexp.MustCompile(`[._:~=-]+`)
	// pathSeparators split a path, the separators and a slash
	pathSeparators = regexp.MustCompile(`[._:~/=-]+`)
	// dottedSeparators split a base64url token, which holds dashes and underscores, only at dots, colons, tildes and equals signs
	dottedSeparators = regexp.MustCompile(`[.:~=]+`)
)

// randomLooking takes a value and tells if it looks like a random credential, whatever its name
func randomLooking(v string) bool { return randomLookingIn(nil, v) }

// randomLookingIn is randomLooking by one set of patterns, or both when its nil, the patterns judge a flag's decoded value
func randomLookingIn(ps *patternSet, v string) bool { return randomLookingBy(ps, v, true) }

// mixedRandomLooking is randomLooking by the mix of characters alone, without drawnAtRandom, for a join of pieces of text, which a split token is joined from
// a token split into words isnt a class the redactor chases, and pieces of text joined run words and bytes together that the word model doesnt know
func mixedRandomLooking(v string) bool { return randomLookingBy(nil, v, false) }

// randomLookingBy is randomLookingIn, with drawnAtRandom judging the run too when drawn is true
func randomLookingBy(ps *patternSet, v string, drawn bool) bool {
	// invoking mayBeRandom, the cheap check first, its defined below
	if !mayBeRandom(v, drawn) {
		return false
	}
	// checking if its too short, not a single token, or an ordinary shape like a hash, digest, UUID or path, if so it isnt judged
	if len(v) < minRandomLength || !tokenShape.MatchString(v) || hexOnly.MatchString(v) || integrity.MatchString(v) || uuid.MatchString(v) || detachedJWS.MatchString(v) || strings.HasPrefix(v, "arn:") ||
		strings.Contains(v, "://") || v == Placeholder {
		return false
	}
	// checking if its a libp2p address, or a host and path whose parts are words, which name places, invoking placeParts, its defined in names.go
	if multiaddr.MatchString(v) || (hostPath.MatchString(v) && placeParts(strings.Split(v, "/")[1:])) {
		return false
	}
	// invoking decodedText to check if its base64, base32 or hex of readable text, like a certificate or a config file, if so the text is judged by the patterns instead, its defined in decode.go
	// text mostly beyond ASCII is what random bytes decode to by chance, about 1 in 60,000 base64 tokens of 16 bytes, so its judged as a token, invoking mostlyASCII, its defined below
	if text, _, ok := decodedText(v); ok && mostlyASCII(text) {
		return false
	}
	// invoking publicBase64 to check if its base64 of a certificate, a public key or an SSH key with no lines around it, if so its public, its defined in public.go
	switch public, broken := publicBase64(v); {
	case broken:
		return true
	case public:
		return false
	}
	// checking if its a flag whose value is base64 of a PEM block, of several lines or of public material, like --tls-cert-base64=, and the text holds no credential, if so its not a token
	// the config file judge reads what it decodes to, with the public material left out (cutPublic in public.go)
	// base64 of one line, a password or user:password after --upstream= or --header=, is still judged, invoking decodedWhyIn, its defined in decode.go
	if m := flagValue.FindStringSubmatch(v); m != nil {
		switch public, broken := publicBase64(m[2]); {
		case broken:
			return true
		case public:
			return false
		}
		if text, how, ok := decodedText(m[2]); ok && decodedWhyIn(ps, text, how) == "" && (strings.Contains(text, "-----BEGIN ") || strings.Count(strings.TrimSpace(text), "\n") >= 2 || cutPublic(text) != text) {
			return false
		}
	}
	// checking if its a path, if so a slash separates too, so /subscriptions/x/resourceGroups/y is judged part by part
	seps := separators
	if strings.HasPrefix(v, "/") {
		seps = pathSeparators
	}
	// invoking longestSegment and random to check if the longest run between separators is long and random, theyre defined below
	if random(longestSegment(v, seps)) {
		return true
	}
	// checking if its a base64url token, where dashes and underscores are part of the token rather than between words
	// a dashed name like shop-api-6d4cf56db6 or SCRAM-SHA-512 doesnt mix both cases all the way through like a random token does
	// the mix is measured on that run, so a key before an = , like the request of request=req_<ULID>, doesnt lend it a case
	seg := longestSegment(v, dottedSeparators)
	if !strings.HasPrefix(v, "/") && mixedCase(seg) && random(seg) {
		return true
	}
	// invoking drawnAtRandom to check if the run reads as drawn at random rather than spelled from words, whichever characters it happens to hold, its defined in drawn.go
	// a random token lacks a digit, a case or a symbol by chance, or is made of one case and digits, as base32 is, which the checks above need
	return drawn && drawnAtRandom(seg)
}

// mostlyASCII tells if three quarters of text's bytes or more are ASCII, as text people write in a config is, random bytes that decode as UTF-8 by chance are mostly beyond it
func mostlyASCII(text string) bool {
	n := 0
	// counting the ASCII bytes
	for i := 0; i < len(text); i++ {
		if text[i] < 0x80 {
			n++
		}
	}
	return n*4 >= len(text)*3
}

// mayBeRandom tells in one pass over the bytes if v could be random-looking, minRandomLength or longer with a run of minLongSegment between dots, colons, tildes or equals signs that holds a digit,
// or, when drawn is true, a run of minRandomLength without one that reads as drawn at random (drawnAtRandom in drawn.go)
// the run random judges is part of such a run whichever separators split it, so a value without one is never random-looking and skips the regular expressions
func mayBeRandom(v string, drawn bool) bool {
	if len(v) < minRandomLength {
		return false
	}
	run, digit, longest, end := 0, false, 0, 0
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '.' || c == ':' || c == '~' || c == '=':
			run, digit = 0, false
			continue
		case '0' <= c && c <= '9':
			digit = true
		}
		if run++; run >= minLongSegment && digit {
			return true
		}
		if run > longest {
			longest, end = run, i+1
		}
	}
	return drawn && longest >= minRandomLength && drawnAtRandom(v[end-longest:end])
}

// shortToken takes a whole value and tells if its a random token of minShortToken to minRandomLength characters, alone, with no word or name in it
// such a short token is judged only as a whole value, as in free text it reads like an id or a name too often, like NGINXTooMany500s
func shortToken(v string) bool {
	if len(v) < minShortToken || len(v) >= minRandomLength || !tokenShape.MatchString(v) || hexOnly.MatchString(v) || v == Placeholder {
		return false
	}
	// invoking nameLike and camelParts, theyre defined in candidate.go and below
	if strictName(v) || nameLike(v) {
		return false
	}
	// both cases, two of each or more, as few letters as it has can lean either way
	upper, lower := 0, 0
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case 'A' <= c && c <= 'Z':
			upper++
		case 'a' <= c && c <= 'z':
			lower++
		}
	}
	return upper >= 2 && lower >= 2 && random(v)
}

// random takes the longest run of a value and tells if its long enough and mixes characters like a random token, with a digit
// a run of letters only, like AmazonEKSWorkerNodePolicy, is words run together, a random token of 20 or more almost always has a digit
// so is a constant's name, words in capitals joined by underscores, like ECDHE_ECDSA_WITH_AES_128_GCM_SHA256
func random(seg string) bool {
	// invoking classes and entropy to check the mix of characters, theyre defined below
	// a run under 20 characters holds few enough that its entropy is measured against the most it could have, a random one has nearly every character different
	// and no run of 7 lower-case letters, which a long word has (letterRun below)
	want := minEntropy
	if len(seg) < 20 {
		// a dashed or underscored id, like GHSA-5p3w-hgjv-f6q3, is an id under 20
		if letterRun(seg) >= 7 || strings.ContainsAny(seg, "-_") {
			return false
		}
		want = math.Log2(float64(len(seg))) - 0.6
	}
	return len(seg) >= minLongSegment && !constantWords.MatchString(seg) && strings.ContainsAny(seg, "0123456789") && classes(seg) >= 3 && entropy(seg) >= want
}

// letterRun gives the longest run of lower-case letters in s that reads as a word (wordShaped)
func letterRun(s string) int {
	best := 0
	for i := 0; i < len(s); {
		k := i
		for k < len(s) && s[k] >= 'a' && s[k] <= 'z' {
			k++
		}
		if k == i {
			i++
			continue
		}
		if k-i > best && wordShaped(s[i:k]) {
			best = k - i
		}
		i = k
	}
	return best
}

// wordShaped tells if a run of lower-case letters could be a word, a vowel and no four consonants in a row but the clusters words have, like the ngth of length or the stgr of postgres, a random run like iojhvla has one
func wordShaped(w string) bool {
	vowel := false
	for i, run := 0, 0; i < len(w); i++ {
		if strings.IndexByte("aeiouy", w[i]) >= 0 {
			vowel, run = true, 0
			continue
		}
		if run++; run >= 4 && !wordClusters[w[i-3:i+1]] {
			return false
		}
	}
	return vowel
}

// wordClusters are the runs of four consonants words have
var wordClusters = map[string]bool{"ngth": true, "stgr": true, "nstr": true, "rstr": true, "mpst": true, "ntst": true, "rtsc": true, "ckst": true, "ngst": true, "tchl": true}

// mixedCase tells if a value has both cases and digits, with between a fifth and four fifths of its letters upper-case, as a random token has
func mixedCase(v string) bool {
	var upper, lower, digit int
	// counting the upper-case and lower-case letters and the digits
	for _, r := range v {
		// checking which kind this rune is
		switch {
		case unicode.IsUpper(r):
			upper++
		case unicode.IsLower(r):
			lower++
		case unicode.IsDigit(r):
			digit++
		}
	}
	letters := upper + lower
	return digit > 0 && letters > 0 && upper*5 >= letters && upper*5 <= letters*4
}

// longestSegment takes a value and the separators to split it at and gives back its longest run between them
// a slash and a plus arent separators unless asked, they are part of base64
func longestSegment(v string, seps *regexp.Regexp) string {
	var best string
	// going through the runs, keeping the longest
	for _, s := range seps.Split(v, -1) {
		// checking if this run is longer than the best so far
		if len(s) > len(best) {
			best = s
		}
	}
	return best
}

// classes takes a string and counts which of lower-case letters, upper-case letters and digits it holds, symbols count as a fourth
func classes(s string) int {
	var lower, upper, digit, other bool
	// going through the runes, marking each kind seen
	for _, r := range s {
		// checking which kind this rune is
		switch {
		case unicode.IsLower(r):
			lower = true
		case unicode.IsUpper(r):
			upper = true
		case unicode.IsDigit(r):
			digit = true
		default:
			other = true
		}
	}
	n := 0
	// counting the kinds seen
	for _, b := range []bool{lower, upper, digit, other} {
		// checking if this kind was seen
		if b {
			n++
		}
	}
	return n
}

// entropy takes a string and gives back its Shannon entropy in bits per character
func entropy(s string) float64 {
	counts := map[rune]int{}
	// counting each rune
	for _, r := range s {
		counts[r]++
	}
	n := float64(len([]rune(s)))
	e := 0.0
	// adding up each rune's share
	for _, c := range counts {
		p := float64(c) / n
		e -= p * math.Log2(p)
	}
	return e
}

// camelParts takes s and tells if its made of words in camel case, and if so whether its a name, like K8sNodeHealthV2AlertRule or GitHubPRv2EventHandlerX1, rather than a token
// a word is a capital or none then two lower-case letters or more, one a vowel, words are half of s or more, with 9 letters or more of them side by side
// between its words a name holds capitals and digits, like CPU, V2 and X1, or a version or K8s, a lower-case letter there, like the q of 7Xq, is a token's
// a word like Token, Secret or Auth says its a credential however its shaped, like MaxRetriesExceededToken9
func camelParts(s string) (words, name bool) {
	return camelPartsOf(s, false)
}

// strictName tells if s is a name by camelParts, its words read as words strictly, so a random token of 32 whose letters fall into runs like Pujbdufk and if by chance isnt taken for one
// its what the payload judge and a short whole value are judged by, a name there exempts a random-looking value outright
func strictName(s string) bool {
	_, name := camelPartsOf(s, true)
	return name
}

// camelPartsOf is camelParts, strictly or not (strictName)
func camelPartsOf(s string, strict bool) (words, name bool) {
	covered, side, longest, clean := 0, 0, 0, true
	var gap strings.Builder
	// going through the words and what lies between them, adding up the letters in words and the longest run of words side by side
	for i := 0; i < len(s); {
		j := i
		// checking if it starts with a capital, if so the word's lower-case letters come after it
		if 'A' <= s[j] && s[j] <= 'Z' {
			j++
		}
		k := j
		// going past the lower-case letters
		for k < len(s) && 'a' <= s[k] && s[k] <= 'z' {
			k++
		}
		// checking if its a word, two lower-case letters or more with a vowel and no four consonants side by side, the capital counts, like the O of Ops, or a protocol's name without one, like Http or Grpc
		// strictly, a run with four consonants side by side, like Whzsq, isnt a word (wordShaped), nor a run of two, like the if of a token, a name's two-letter words are In, On and the like (nameGapParts)
		w := strings.ToLower(s[i:k])
		if k-j >= 2 && (!strict || k-i >= 3) && (vowelless[w] || strict && wordShaped(w) || !strict && strings.ContainsAny(w, "aeiouy")) {
			// checking if whats between this word and the last, or the word itself, isnt a name's
			// the Auth of OAuth names a protocol rather than a credential
			if !nameGap(gap.String(), strict) || (credentialWords[w] && !(w == "auth" && strings.HasSuffix(gap.String(), "O"))) {
				clean = false
			}
			gap.Reset()
			covered, side = covered+k-i, side+k-i
			longest = max(longest, side)
			i = k
			continue
		}
		next := max(k, i+1)
		gap.WriteString(s[i:next])
		side, i = 0, next
	}
	words = longest >= 9 && covered*2 >= len(s)
	// strictly, a name is words for two thirds of it, like oldPodHasNodeP7SAAudience, a random token's words by chance rarely are
	if strict && covered*3 < len(s)*2 {
		return words, false
	}
	return words, words && clean && nameGap(gap.String(), strict)
}

// nameGap takes what lies between two words of a name and tells if a name could hold it, capitals and digits, with versions like v1beta2 and rc1, K8s, and short words like In
func nameGap(gap string, strict bool) bool {
	parts := nameGapParts
	if strict {
		parts = strictGapParts
	}
	return !strings.ContainsAny(parts.ReplaceAllString(gap, ""), "abcdefghijklmnopqrstuvwxyz")
}

// vowelless are the words a name holds that have no vowel, protocols and formats like http and grpc
var vowelless = map[string]bool{"http": true, "https": true, "grpc": true, "tcp": true, "dns": true, "tls": true, "ssl": true, "sql": true, "xml": true, "html": true, "css": true, "rpc": true, "cdn": true, "smtp": true, "ldap": true, "ssh": true, "jwt": true, "crd": true, "pvc": true, "cpu": true, "gpu": true, "rbac": true}

var (
	// nameGapParts matches the parts with lower-case letters a name holds between its words, K8s, versions like v2, beta2 and rc1, and words of two letters like In and On
	nameGapParts = regexp.MustCompile(`(?i:k8s|v\d+|alpha\d*|beta\d*|rc\d*)|At|By|Go|In|Is|No|Of|On|Or|To|Up`)
	// strictGapParts are nameGapParts with the two-letter words in either case, as strictly a run of two letters is between words, like the is of isEnabled
	strictGapParts = regexp.MustCompile(`(?i:k8s|v\d+|alpha\d*|beta\d*|rc\d*|at|by|go|in|is|no|of|on|or|to|up)`)
	// credentialWords are the words that say a value is a credential, a name joined from words that holds one isnt taken for a name
	credentialWords = map[string]bool{"token": true, "tokens": true, "secret": true, "secrets": true, "password": true, "passwd": true, "key": true, "keys": true, "auth": true, "credential": true, "credentials": true}
)

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
