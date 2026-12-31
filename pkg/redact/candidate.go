// judges free text by its candidates, not as a whole value: every run of a token's characters is a candidate, whatever the prose around it,
// and the pieces of a token cut apart, by spaces, = or ;, line endings, YAML blocks, sibling keys or a few words between them, are joined back and judged too
// a cheap one-pass check (goose) runs first on each run, so only the runs that could be a token or encoded text get the deep judge

package redact

import (
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"
)

const (
	// minCandidate is the shortest run judged by itself, a random token or an encoded credential isnt shorter
	minCandidate = 16
	// maxJoinPieces is the most pieces one join takes, a token cut in four is joined back, more is prose
	maxJoinPieces = 4
	// maxJoinLength is the longest join, a token is shorter
	maxJoinLength = 96
	// maxJoinFiller is the most words a join steps over between two of its pieces, a key, a YAML block's or anchor's name, or a word like then
	maxJoinFiller = 3
	// minSpacedRun is the fewest pieces of 1 to 3 characters a spaced-out token is cut into, like Q 7 x T or Q7x T2v Lm9
	minSpacedRun = 6
	// maxAnnotationToken is the longest run of an annotation judged as a token, a longer one is a file kept there, like a compressed state, judged by what it decodes to
	maxAnnotationToken = 512
	// cutWhy is why a token cut into pieces is hidden
	cutWhy = "a random-looking value cut into pieces"
)

// goose tells in one pass if a run could be a token or encoded text, so the deep judge runs only on those, it's the cheap check first
// a run of lower-case letters and punctuation, like a path, a host or a dashed name, or of digits alone, like a number or a date, isnt one
func goose(w string) bool {
	workcount.Add(len(w))
	if len(w) < minCandidate {
		return false
	}
	upper, digit, lower := false, false, false
	for i := 0; i < len(w); i++ {
		c := w[i]
		switch {
		case 'A' <= c && c <= 'Z':
			upper = true
		case '0' <= c && c <= '9':
			digit = true
		case 'a' <= c && c <= 'z':
			lower = true
		}
	}
	return upper || digit && lower
}

// tokPiece is a run of a token's characters in text that could be part of a join, a part (partPiece) or a piece of 1 to 3 characters, which of the texts joined it came from,
// and gap, how many other pieces, fillers, came between it and the one before
type tokPiece struct {
	text     string
	src, gap int
	// loose is whether its a loose part (loosePart) rather than a part, joined only with a part
	loose bool
}

// pieceByte tells if a byte is part of a piece, a letter, a digit, or + / _ -, base64's and base64url's alphabets, every other byte cuts a token
func pieceByte(c byte) bool {
	return c < 0x80 && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '_' || c == '-')
}

// pieces gathers the pieces of texts fed to it in order, that could be part of a join, each filler between counted in a piece's gap rather than kept
// pieces of 1 to 3 characters are kept only in a run of minSpacedRun or more, a spaced-out token, a shorter run counts as fillers, so a value of many short words keeps little
type pieces struct {
	ps     []tokPiece
	gap    int
	shorts []tokPiece
}

// add feeds s, from src, to the pieces
func (b *pieces) add(s string, src int) {
	for i := 0; i < len(s); {
		if !pieceByte(s[i]) {
			i++
			continue
		}
		// a run of hex bytes joined by colons, as openssl writes a fingerprint, a serial or a key's numbers, is one number, a filler, never a spaced-out token
		if k := colonHex(s, i); k > i {
			b.endShorts()
			b.gap++
			i = k
			continue
		}
		k := i
		for k < len(s) && pieceByte(s[k]) {
			k++
		}
		p := s[i:k]
		i = k
		if len(p) <= 3 {
			if len(b.shorts) == 0 {
				b.shorts = append(b.shorts, tokPiece{p, src, b.gap, false})
				b.gap = 0
			} else {
				b.shorts = append(b.shorts, tokPiece{p, src, 0, false})
			}
			continue
		}
		b.endShorts()
		// a piece of lower-case letters and dashes alone, a word or a dashed name, is neither a part nor a loose part, both need a capital or a digit
		if !upperOrDigit(p) {
			b.gap++
			continue
		}
		// checking if its a piece already found a filler, as the same words come up in every config file
		if fillerPiece(p) {
			b.gap++
			continue
		}
		// invoking partPiece, its defined below
		if partPiece(p) {
			b.ps = append(b.ps, tokPiece{p, src, b.gap, false})
			b.gap = 0
		} else if loosePart(p) {
			b.ps = append(b.ps, tokPiece{p, src, b.gap, true})
			b.gap = 0
		} else {
			b.gap++
			// keeping it, only fillers are kept, never a part, invoking keepFillerPiece, its defined in runcache.go
			keepFillerPiece(p)
		}
	}
}

// colonHex gives back where a run of two or more hex bytes joined by colons that starts at i ends, like E7:93:C9 or 00:c4:1f:, or i when none starts there
func colonHex(s string, i int) int {
	hex := func(c byte) bool { return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F' }
	n, k := 0, i
	for k+1 < len(s) && hex(s[k]) && hex(s[k+1]) && (k+2 == len(s) || !pieceByte(s[k+2])) {
		n++
		k += 2
		if k < len(s) && s[k] == ':' {
			k++
			continue
		}
		break
	}
	if n < 2 {
		return i
	}
	return k
}

// upperOrDigit tells if p holds a capital or a digit
func upperOrDigit(p string) bool {
	workcount.Add(len(p))
	for i := 0; i < len(p); i++ {
		if c := p[i]; 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' {
			return true
		}
	}
	return false
}

// endShorts ends a run of short pieces, kept when its a spaced-out token's length, counted as fillers otherwise
func (b *pieces) endShorts() {
	if len(b.shorts) >= minSpacedRun {
		b.ps = append(b.ps, b.shorts...)
	} else if len(b.shorts) > 0 {
		b.gap += b.shorts[0].gap + len(b.shorts)
	}
	b.shorts = b.shorts[:0]
}

// list gives the pieces fed so far
func (b *pieces) list() []tokPiece {
	b.endShorts()
	return b.ps
}

// pieceList gives the pieces of texts, in order, that could be part of a join (pieces)
func pieceList(texts ...string) []tokPiece {
	var b pieces
	for src, s := range texts {
		b.add(s, src)
	}
	return b.list()
}

// allPieces gives every piece of s, fillers too
func allPieces(s string) []string {
	workcount.Add(len(s))
	var out []string
	for i := 0; i < len(s); {
		if !pieceByte(s[i]) {
			i++
			continue
		}
		k := i
		for k < len(s) && pieceByte(s[k]) {
			k++
		}
		out = append(out, s[i:k])
		i = k
	}
	return out
}

// partPiece tells if a piece could be part of a cut token, by tokenPiece, 4 characters or more, a word, a constant's name, a number, a UUID or hex isnt one, it's a filler a join steps over
// a shorter piece is part of a join only in a spaced-out run (joinWhy)
func partPiece(p string) bool {
	workcount.Add(len(p))
	if len(p) < minRunPiece {
		return false
	}
	// the cheap check first, a letter and a digit or a capital past the first byte, as tokenPiece needs, so its patterns run on few pieces
	letter, other := false, false
	for i := 0; i < len(p); i++ {
		c := p[i]
		switch {
		case 'a' <= c && c <= 'z':
			letter = true
		case 'A' <= c && c <= 'Z':
			letter = true
			other = other || i > 0
		case '0' <= c && c <= '9':
			other = true
		}
	}
	// invoking nameLike and tokenPiece, theyre defined below and in payload.go
	return letter && other && !nameLike(p) && tokenPiece(p)
}

// loosePart tells if a piece of 12 or more could be the half of a cut token that reads as a name by chance, like YaibufnupGJHei7t, both cases and a digit or 3 capitals, not a UUID or hex
// a loose part is joined only with a part (partPiece), and the join judged as a token, so a name beside a word stays
func loosePart(p string) bool {
	workcount.Add(len(p))
	if len(p) < 12 || len(p) > maxJoinLength {
		return false
	}
	// the longest part between - and _ is judged, a dashed name like X-Amz-SignedHeaders is words
	seg := ""
	for _, x := range strings.FieldsFunc(p, func(r rune) bool { return r == '-' || r == '_' }) {
		if len(x) > len(seg) {
			seg = x
		}
	}
	if len(seg) < 12 {
		return false
	}
	upper, lower, digit := 0, false, false
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case 'A' <= c && c <= 'Z':
			upper++
		case 'a' <= c && c <= 'z':
			lower = true
		case '0' <= c && c <= '9':
			digit = true
		default:
			return false
		}
	}
	return lower && (upper > 0 && digit || upper >= 3) && !uuid.MatchString(p) && !quantity.MatchString(p)
}

// nameLike tells if a piece reads as a name, words, capitals like IP or CPU, versions like v4, short numbers and quantities like 100m or 128Mi, as ClusterIP, IPv6, requestsCPU or s3ForcePathStyle do
// a random token has a lone lower-case letter or one between digits somewhere, which no name has, or isnt words for half its length
func nameLike(p string) bool {
	workcount.Add(len(p))
	if quantity.MatchString(p) {
		return true
	}
	isUpper := func(c byte) bool { return 'A' <= c && c <= 'Z' }
	isLower := func(c byte) bool { return 'a' <= c && c <= 'z' }
	isDigit := func(c byte) bool { return '0' <= c && c <= '9' }
	// words counts the letters in words, a name longer than 12 is words for half of it or more, like serviceIPFamilies, a random token rarely is
	words := 0
	for i := 0; i < len(p); {
		c := p[i]
		switch {
		case c == '-' || c == '_':
			i++
		case isDigit(c):
			k := i
			for k < len(p) && isDigit(p[k]) {
				k++
			}
			// a number of up to 4 digits, like the 2 of http2 or the 500 of 500s
			if k-i > 4 {
				return false
			}
			i = k
		case isUpper(c) || isLower(c):
			k := i
			for k < len(p) && isUpper(p[k]) {
				k++
			}
			caps := k - i
			l := k
			for l < len(p) && isLower(p[l]) {
				l++
			}
			lower := l - k
			switch {
			case lower == 0:
				// capitals alone, like IP or CPU
				if caps > 6 {
					return false
				}
			case lower == 1 && p[k] == 'v' && l < len(p) && isDigit(p[l]):
				// capitals then a version, like IPv4
			case lower == 1 && l == len(p) && caps <= 1:
				// a last letter, like the s of 500s or K8s
			case lower == 1 && caps == 0 && l < len(p) && isDigit(p[l]) && (i == 0 || p[i-1] == '-' || p[i-1] == '_'):
				// a first letter before a number, like the s of s3 or the e of e2e
			case lower >= 2:
				// a word, its capital the last of the capitals before it, which are a name like the IP of IPFamilies
				w := strings.ToLower(p[max(k-1, i):l])
				if caps == 0 {
					w = p[k:l]
				}
				if !wordShaped(w) && !vowelless[w] {
					return false
				}
				words += len(w)
			default:
				return false
			}
			i = l
		default:
			return false
		}
	}
	return len(p) <= 12 || words*2 >= len(p)
}

// quantity matches a Kubernetes quantity, like 100m, 128Mi or 2Gi
var quantity = workcount.MustCompile(`^[0-9]+(?:\.[0-9]+)?(?:m|k|Ki|Mi|Gi|Ti|Pi|Ei|M|G|T|P|E)?$`)

// joinWhy takes pieces and tells why a join of them is a secret, with the indexes of the pieces it took, or empty when none is
// a join is 2 to maxJoinPieces part pieces in order, stepping over up to maxJoinFiller fillers between two, of maxJoinLength or less
// a spaced-out token, minSpacedRun pieces or more of 1 to 3 characters side by side, is joined whole
func (j *payloadJudge) joinWhy(ps []tokPiece) (string, []int) {
	if len(ps) < 2 {
		return "", nil
	}
	// the spaced-out runs, pieces of 1 to 3 characters side by side with no filler between
	for i := 0; i < len(ps); {
		k := i
		for k < len(ps) && len(ps[k].text) <= 3 && (k == i || ps[k].gap == 0) && k-i < maxJoinLength {
			k++
		}
		if k-i >= minSpacedRun {
			var b strings.Builder
			for _, p := range ps[i:k] {
				b.WriteString(p.text)
			}
			if why := j.joinedWhy(b.String()); why != "" {
				return why, seq(i, k)
			}
		}
		i = max(k, i+1)
	}
	took := make([]int, 0, maxJoinPieces)
	for i := range ps {
		// the pieces of 4 characters or more are parts, the shorter ones are fillers here
		if len(ps[i].text) <= 3 {
			continue
		}
		took = append(took[:0], i)
		joined := ps[i].text
		// strict is whether the join holds a part, a join of loose parts alone is names side by side
		strict := !ps[i].loose
		filler := 0
		for k := i + 1; k < len(ps) && len(took) < maxJoinPieces; k++ {
			if filler += ps[k].gap; filler > maxJoinFiller {
				break
			}
			if len(ps[k].text) <= 3 {
				if filler++; filler > maxJoinFiller {
					break
				}
				continue
			}
			if len(joined)+len(ps[k].text) > maxJoinLength {
				break
			}
			filler = 0
			joined += ps[k].text
			took = append(took, k)
			strict = strict || !ps[k].loose
			if !strict {
				continue
			}
			if why := j.joinedWhy(joined); why != "" {
				return why, took
			}
		}
	}
	return "", nil
}

// joinedWhy judges a join, by the credential patterns, as a random token, and decoded
func (j *payloadJudge) joinedWhy(joined string) string {
	// a join shorter than 20 is too likely to be words and numbers side by side, like -Xmx512m and +UseG1GC
	if len(joined) < 20 {
		return ""
	}
	// invoking matchValue and randomLooking, theyre defined in patterns.go and entropy.go
	if why := matchValue(joined); why != "" {
		return why + " cut into pieces"
	}
	if randomLooking(joined) {
		return cutWhy
	}
	return ""
}

// seq gives the indexes from i up to k
func seq(i, k int) []int {
	out := make([]int, 0, k-i)
	for x := i; x < k; x++ {
		out = append(out, x)
	}
	return out
}

// candidatesWhy takes text and tells why a candidate in it is a secret, each run of a token's characters that passes goose judged by itself, decoded too, then the joins of its pieces
func (j *payloadJudge) candidatesWhy(s string, depth int) string {
	for i := 0; i < len(s); {
		if !payloadByte(s[i]) {
			i++
			continue
		}
		k := i
		for k < len(s) && payloadByte(s[k]) {
			k++
		}
		w := s[i:k]
		i = k
		// invoking goose, the cheap check, then judgeWord, its defined in payload.go
		if !goose(w) || strings.Contains(w, Placeholder) {
			continue
		}
		if why := j.judgeWord(w, depth); why != "" {
			return why
		}
	}
	why, _ := j.joinWhy(pieceList(s))
	return why
}

// candidateWhy is candidatesWhy of a value with no config file in it, like one line of prose, a command line or an annotation
func candidateWhy(s string) string {
	// invoking cutPublicOf to leave out each certificate, public key and signature proven one, and find a private key in a block of any name, and withoutExamples for the vendors' example keys, theyre defined in public.go and examples.go
	s, why := cutPublicOf(s)
	if why != "" {
		return why
	}
	s, _ = withoutExamples(s, s)
	j := payloadJudge{value: true}
	return j.candidatesWhy(s, 0)
}

// annotationWhy is candidateWhy of an annotation, whose runs past maxAnnotationToken are files, not tokens
func annotationWhy(s string) string {
	workcount.Add(len(s))
	s, why := cutPublicOf(s)
	if why != "" {
		return why
	}
	s, _ = withoutExamples(s, s)
	j := payloadJudge{value: true}
	for i := 0; i < len(s); {
		if !payloadByte(s[i]) {
			i++
			continue
		}
		k := i
		for k < len(s) && payloadByte(s[k]) {
			k++
		}
		w := s[i:k]
		i = k
		// invoking goose and judgeWord, theyre defined above and in payload.go
		if len(w) <= maxAnnotationToken && goose(w) {
			if why := j.judgeWord(w, 0); why != "" {
				return why
			}
		}
	}
	why, _ = j.joinWhy(pieceList(s))
	return why
}

// siblingJoin takes the strings of one object's or list's entries, in order, and tells why a token cut across them is a secret, with the indexes of the strings it took
// like a ConfigMap's data keys part1 and part2, or two env vars in one container, each holding half
func siblingJoin(vals []string) (string, []int) {
	if len(vals) < 2 {
		return "", nil
	}
	ps := pieceList(vals...)
	j := payloadJudge{value: true}
	why, took := j.joinWhy(ps)
	if why == "" {
		return "", nil
	}
	var srcs []int
	for _, t := range took {
		if s := ps[t].src; len(srcs) == 0 || srcs[len(srcs)-1] != s {
			srcs = append(srcs, s)
		}
	}
	// a join inside one string was judged with that string already, its only a sibling join when it took two or more
	if len(srcs) < 2 {
		return "", nil
	}
	return why + " across keys", srcs
}

// knownAnnotation tells if an annotation's key is one whose value is never a secret by its shape, a checksum Helm charts write, the last applied configuration kubectl writes, which is judged as the object it copies, or a Deployment's revision
func knownAnnotation(k string) bool {
	return strings.HasPrefix(k, "checksum/") || k == "kubectl.kubernetes.io/last-applied-configuration" || k == "deployment.kubernetes.io/revision"
}

// confusables are the Cyrillic and Greek letters that look like Latin ones, folded to them so a key written with one, like pаssword with a Cyrillic а, is judged as the name it reads as
var confusables = strings.NewReplacer(
	"а", "a", "е", "e", "о", "o", "р", "p", "с", "c", "у", "y", "х", "x", "і", "i", "ј", "j", "ѕ", "s", "ԁ", "d", "ԛ", "q", "ԝ", "w", "һ", "h", "ӏ", "l",
	"А", "A", "В", "B", "Е", "E", "К", "K", "М", "M", "Н", "H", "О", "O", "Р", "P", "С", "C", "Т", "T", "Х", "X", "У", "Y", "Ѕ", "S", "І", "I", "Ј", "J",
	"α", "a", "ο", "o", "ρ", "p", "ε", "e", "ι", "i", "κ", "k", "ν", "v", "τ", "t", "υ", "u", "χ", "x",
	"Α", "A", "Β", "B", "Ε", "E", "Ζ", "Z", "Η", "H", "Ι", "I", "Κ", "K", "Μ", "M", "Ν", "N", "Ο", "O", "Ρ", "P", "Τ", "T", "Υ", "Y", "Χ", "X",
)

// folded gives s with its confusables folded to the Latin letters they look like, s itself when its ASCII
func folded(s string) string {
	workcount.Add(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return confusables.Replace(s)
		}
	}
	return s
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
