package redactor

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/bits"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// Run is what one e2e run's redaction knows, held only in memory and only as HMACs under a key made for the run, never a value:
// the values the run planted itself, its own Secrets, known from what it applied, never read back from a cluster,
// and every value a rule took out of any file of the run, so a value hidden once is hidden in every later document, line and file
// a known value is found anywhere in text, inside a word too, after the text is normalized: ANSI colors out, line breaks and the
// --timestamps prefix and indent after them joined, escapes undone to a fixed point, and each hex or base64 word decoded, layer by layer
// a value taken out by a rule is found as a word, trimmed of quotes, markdown and punctuation, in the same normalized views
type Run struct {
	key []byte
	// base is the rolling hash's base, random for the run
	base uint64

	mu sync.Mutex
	// known holds the HMAC of each known value and of each of its encodings, fp each one's keyed rolling hash by its length, for the scan
	known map[[sha256.Size]byte]bool
	fp    map[int]map[uint64]bool
	// seen holds the HMAC of each value a rule took out, found as a word
	seen map[[sha256.Size]byte]bool
}

// NewRun gives a Run with a new random key, which is never written anywhere
func NewRun() *Run {
	var k [40]byte
	if _, err := rand.Read(k[:]); err != nil {
		panic("redactor: no random key: " + redact.Scrub(err))
	}
	return &Run{key: k[:32], base: binary.LittleEndian.Uint64(k[32:])%(mersenne61-512) + 256,
		known: map[[sha256.Size]byte]bool{}, fp: map[int]map[uint64]bool{}, seen: map[[sha256.Size]byte]bool{}}
}

// mac gives the HMAC of s under the run's key
func (r *Run) mac(s string) [sha256.Size]byte {
	m := hmac.New(sha256.New, r.key)
	m.Write([]byte(s))
	var out [sha256.Size]byte
	copy(out[:], m.Sum(nil))
	return out
}

// Learn takes a value the run planted and holds it as HMACs, of it, trimmed, each line of it 8 characters or more, and each of their encodings,
// base64 once and twice, hex, URL- and JSON-escaped, so an encoding inside a longer word is found too, a value of any length is learned
func (r *Run) Learn(v string) {
	if strings.TrimSpace(v) == "" || strings.Contains(v, Placeholder) {
		return
	}
	forms := map[string]bool{v: true, strings.TrimSpace(v): true}
	if strings.Contains(v, "\n") {
		for _, l := range strings.Split(v, "\n") {
			if l = strings.TrimSpace(l); len(l) >= 8 {
				forms[l] = true
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for f := range forms {
		if f == "" {
			continue
		}
		b64 := base64.StdEncoding.EncodeToString([]byte(f))
		for _, e := range []string{f, b64, strings.TrimRight(b64, "="), base64.URLEncoding.EncodeToString([]byte(f)),
			strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(b64)), "="), hex.EncodeToString([]byte(f)),
			strings.ToUpper(hex.EncodeToString([]byte(f))), url.QueryEscape(f), url.PathEscape(f), jsonEscaped(f)} {
			r.add(e)
		}
	}
}

// add holds one form, the lock held
func (r *Run) add(f string) {
	if f == "" {
		return
	}
	r.known[r.mac(f)] = true
	if r.fp[len(f)] == nil {
		r.fp[len(f)] = map[uint64]bool{}
	}
	r.fp[len(f)][r.roll([]byte(f))] = true
}

// jsonEscaped gives s as it is inside a JSON string
func jsonEscaped(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// LearnValues reads values one a line, each in base64, as the run hands them over an inherited descriptor or stdin, and learns each
func (r *Run) LearnValues(in io.Reader) (int, error) {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64*1024), 16<<20)
	n := 0
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(l)
		if err != nil {
			return n, errors.New("a known value isnt base64")
		}
		r.Learn(string(b))
		n++
	}
	return n, sc.Err()
}

// LearnManifest takes a manifest the run applies, YAML or JSON, one document or many or a List, and learns the value of each Secret in it,
// its data decoded from base64 and its stringData, never writing one
func (r *Run) LearnManifest(in []byte) error {
	rd := k8syaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(in)))
	for {
		d, err := rd.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var v any
		if err := yaml.Unmarshal(d, &v); err != nil {
			return err
		}
		r.learnObject(v)
	}
}

// learnObject learns the values of a Secret, or of each Secret of a List
func (r *Run) learnObject(v any) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	if items, ok := m["items"].([]any); ok {
		for _, it := range items {
			r.learnObject(it)
		}
	}
	if m["kind"] != "Secret" {
		return
	}
	if d, ok := m["data"].(map[string]any); ok {
		for _, x := range d {
			if s, ok := x.(string); ok {
				if b, err := base64.StdEncoding.DecodeString(s); err == nil {
					r.Learn(string(b))
				}
			}
		}
	}
	if d, ok := m["stringData"].(map[string]any); ok {
		for _, x := range d {
			if s, ok := x.(string); ok {
				r.Learn(s)
			}
		}
	}
}

// See holds a value a rule took out, so it is hidden wherever else it is, as a word, those under 6 characters left out, so a short word a rule
// took out with its value, like a key, isnt hidden everywhere
func (r *Run) See(v string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, t := range []string{strings.TrimSpace(v), trimEdges(strings.TrimSpace(v))} {
		if len(t) >= 6 && !strings.Contains(t, Placeholder) {
			r.seen[r.mac(t)] = true
		}
	}
}

// Sizes gives how many forms are known and how many values are seen, never a value
func (r *Run) Sizes() (known, seen int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.known), len(r.seen)
}

// mersenne61 is the rolling hash's modulus, 2^61-1
const mersenne61 = 1<<61 - 1

// mulmod gives a*b mod 2^61-1, a and b under it
func mulmod(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	// a*b = hi*2^64 + lo, and 2^64 is 8 mod 2^61-1
	x := (lo & mersenne61) + (lo >> 61) + (hi << 3)
	x = (x & mersenne61) + (x >> 61)
	if x >= mersenne61 {
		x -= mersenne61
	}
	return x
}

// push adds byte c to rolling hash h
func (r *Run) push(h uint64, c byte) uint64 {
	h = mulmod(h, r.base) + uint64(c) + 1
	if h >= mersenne61 {
		h -= mersenne61
	}
	return h
}

// roll gives the keyed rolling hash of b
func (r *Run) roll(b []byte) uint64 {
	var h uint64
	for _, c := range b {
		h = r.push(h, c)
	}
	return h
}

// view is text as it is matched, each of its bytes with the span of the original text it stands for
type view struct {
	b  []byte
	at [][2]int
}

// identity gives the view of s as it is
func identity(s string) view {
	v := view{b: []byte(s), at: make([][2]int, len(s))}
	for i := range v.b {
		v.at[i] = [2]int{i, i + 1}
	}
	return v
}

// timestamp is the prefix kubectl logs --timestamps puts on each line
var timestamp = regexp.MustCompile(`^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d) `)

// joined gives the view with each line break taken out, with a backslash or carriage return before it, and the --timestamps prefix and the
// indent after it, so a value split across lines reads whole
func joined(v view) view {
	out := view{b: make([]byte, 0, len(v.b)), at: make([][2]int, 0, len(v.b))}
	start, stamp := true, true
	for i := 0; i < len(v.b); i++ {
		if start {
			if stamp {
				stamp = false
				if m := timestamp.FindIndex(v.b[i:min(len(v.b), i+64)]); m != nil {
					i += m[1] - 1
					continue
				}
			}
			if v.b[i] == ' ' || v.b[i] == '\t' {
				continue
			}
			start = false
		}
		c := v.b[i]
		// a zero-width character, U+200B to U+200D, U+2060 or U+FEFF, or a soft hyphen, parts no word a reader sees
		if n := invisible(v.b[i:]); n > 0 {
			i += n - 1
			continue
		}
		if c == '\n' {
			for len(out.b) > 0 && (out.b[len(out.b)-1] == '\r' || out.b[len(out.b)-1] == '\\') {
				out.b, out.at = out.b[:len(out.b)-1], out.at[:len(out.at)-1]
			}
			start, stamp = true, true
			continue
		}
		out.b = append(out.b, c)
		out.at = append(out.at, v.at[i])
	}
	return out
}

// invisible gives the length of the zero-width character or soft hyphen b starts with, 0 when it starts with none
func invisible(b []byte) int {
	switch {
	case len(b) >= 3 && b[0] == 0xe2 && b[1] == 0x80 && b[2] >= 0x8b && b[2] <= 0x8d,
		len(b) >= 3 && b[0] == 0xe2 && b[1] == 0x81 && b[2] == 0xa0,
		len(b) >= 3 && b[0] == 0xef && b[1] == 0xbb && b[2] == 0xbf:
		return 3
	case len(b) >= 2 && b[0] == 0xc2 && b[1] == 0xad:
		return 2
	}
	return 0
}

// escapes are the one-letter backslash escapes undone
var escapes = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', '"': '"', '\\': '\\', '/': '/', '\'': '\'', 'b': '\b', 'f': '\f'}

// unescaped gives the view with each JSON or shell backslash escape and URL escape undone once, and tells if one was
func unescaped(v view) (view, bool) {
	out := view{b: make([]byte, 0, len(v.b)), at: make([][2]int, 0, len(v.b))}
	changed := false
	span := func(i, j int) [2]int { return [2]int{v.at[i][0], v.at[j-1][1]} }
	emit := func(c byte, s [2]int) {
		out.b = append(out.b, c)
		out.at = append(out.at, s)
	}
	for i := 0; i < len(v.b); i++ {
		c := v.b[i]
		if c == '\\' && i+1 < len(v.b) {
			n := v.b[i+1]
			if n == 'u' && i+6 <= len(v.b) {
				if x, err := strconv.ParseUint(string(v.b[i+2:i+6]), 16, 32); err == nil {
					var e [4]byte
					k := utf8.EncodeRune(e[:], rune(x))
					for _, ec := range e[:k] {
						emit(ec, span(i, i+6))
					}
					i += 5
					changed = true
					continue
				}
			}
			if x, ok := escapes[n]; ok {
				emit(x, span(i, i+2))
				i++
				changed = true
				continue
			}
		}
		if c == '%' && i+2 < len(v.b) {
			if x, err := strconv.ParseUint(string(v.b[i+1:i+3]), 16, 8); err == nil {
				emit(byte(x), span(i, i+3))
				i += 2
				changed = true
				continue
			}
		}
		emit(c, v.at[i])
	}
	return out, changed
}

// views gives the views of s a value is looked for in: s, joined, and each unescaping of it to a fixed point, joined too
func views(s string) []view {
	v := identity(s)
	out := []view{v, joined(v)}
	for i := 0; i < 6; i++ {
		u, changed := unescaped(v)
		if !changed {
			break
		}
		out = append(out, u, joined(u))
		v = u
	}
	return out
}

// tokenWord is a word that can be hex or base64, a layer to decode, and hexBytes a run of hex bytes apart by spaces or colons, as a dump prints them
var (
	tokenWord = regexp.MustCompile(`[A-Za-z0-9+/_-]{8,}={0,2}`)
	hexBytes  = regexp.MustCompile(`\b[0-9A-Fa-f]{2}(?:[ :][0-9A-Fa-f]{2}){3,}\b`)
)

// seenWord is a word a value a rule took out is looked for as, what lies between spaces, quotes and the punctuation that parts a key from a value,
// and seenPart a part of one, between the colons, slashes, at signs, query marks and ampersands of a URL
var (
	seenWord = regexp.MustCompile("[^\\s\"'`,;()\\[\\]{}<>=|\\\\]+")
	seenPart = regexp.MustCompile("[^\\s\"'`,;()\\[\\]{}<>=|\\\\:/@?&#]+")
)

// edges are the markdown and punctuation a word is trimmed of
const edges = ".,:;!?*_~#>`'\"()[]{}<>"

// trimEdges takes the markdown and punctuation off a word's ends
func trimEdges(w string) string { return strings.Trim(w, edges) }

// Hide gives s back with every known value and every value seen before replaced by Placeholder, wherever and however it is
func (r *Run) Hide(s string) string {
	if r == nil || s == "" {
		return s
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.known) == 0 && len(r.seen) == 0 {
		return s
	}
	mask := make([]bool, len(s))
	if !r.mark(s, mask, 0) {
		return s
	}
	return masked(s, mask)
}

// masked replaces each run of masked bytes of s with Placeholder
func masked(s string, mask []bool) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if !mask[i] {
			b.WriteByte(s[i])
			i++
			continue
		}
		for i < len(s) && mask[i] {
			i++
		}
		b.WriteString(Placeholder)
	}
	return b.String()
}

// mark sets mask over each byte of s that is part of a known or seen value and tells if one was, depth counts the layers of hex or base64 decoded
func (r *Run) mark(s string, mask []bool, depth int) bool {
	hit := false
	set := func(v view, i, j int) {
		for k := i; k < j; k++ {
			for x := v.at[k][0]; x < v.at[k][1]; x++ {
				mask[x] = true
			}
		}
		hit = true
	}
	lens := make([]int, 0, len(r.fp))
	for n := range r.fp {
		lens = append(lens, n)
	}
	sort.Ints(lens)
	for _, v := range views(s) {
		// each known value, inside a word too, by its rolling hash first and its HMAC to be sure
		for _, n := range lens {
			if n > len(v.b) {
				break
			}
			r.scan(v, n, set)
		}
		// each seen value, and each known one too, as a word or a part of one, trimmed of its edges
		for _, re := range []*regexp.Regexp{seenWord, seenPart} {
			for _, m := range re.FindAllIndex(v.b, -1) {
				w := string(v.b[m[0]:m[1]])
				t := trimEdges(w)
				if t == "" {
					continue
				}
				off := m[0] + strings.Index(w, t)
				if h := r.mac(t); r.seen[h] || r.known[h] {
					set(v, off, off+len(t))
				}
			}
		}
		// each hex or base64 word, decoded and looked in again, up to four layers, hidden whole when it holds one
		if depth < 4 {
			for _, m := range tokenWord.FindAllIndex(v.b, -1) {
				for _, d := range decodings(string(v.b[m[0]:m[1]])) {
					if r.mark(d, make([]bool, len(d)), depth+1) {
						set(v, m[0], m[1])
						break
					}
				}
			}
			for _, m := range hexBytes.FindAllIndex(v.b, -1) {
				h := strings.NewReplacer(" ", "", ":", "").Replace(string(v.b[m[0]:m[1]]))
				if b, err := hex.DecodeString(h); err == nil && printable(b) && r.mark(string(b), make([]bool, len(b)), depth+1) {
					set(v, m[0], m[1])
				}
			}
		}
	}
	return hit
}

// scan looks in v for each known value n bytes long
func (r *Run) scan(v view, n int, set func(view, int, int)) {
	fps := r.fp[n]
	// pow is base^(n-1), what the byte leaving the window weighs
	pow := uint64(1)
	for i := 1; i < n; i++ {
		pow = mulmod(pow, r.base)
	}
	var h uint64
	for i, c := range v.b {
		if i >= n {
			h = (h + mersenne61 - mulmod(uint64(v.b[i-n])+1, pow)) % mersenne61
		}
		h = r.push(h, c)
		if i+1 < n || !fps[h] {
			continue
		}
		at := i + 1 - n
		if !r.known[r.mac(string(v.b[at:i+1]))] {
			continue
		}
		// a value under 6 characters counts only as a whole word, one inside a longer word could be any word's letters
		if n < 6 && (at > 0 && wordByte(v.b[at-1]) || i+1 < len(v.b) && wordByte(v.b[i+1])) {
			continue
		}
		set(v, at, i+1)
	}
}

// wordByte tells if c is a letter or a digit
func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

// decodings gives what a word decodes to as hex or base64 that is printable text
func decodings(w string) []string {
	var out []string
	if len(w)%2 == 0 && isHex(w) {
		if b, err := hex.DecodeString(w); err == nil && printable(b) {
			out = append(out, string(b))
		}
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(w); err == nil && printable(b) {
			out = append(out, string(b))
			break
		}
	}
	return out
}

// isHex tells if w is hex digits only
func isHex(w string) bool {
	for i := 0; i < len(w); i++ {
		c := w[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// printable tells if b is UTF-8 text with no control character but tab, newline and carriage return
func printable(b []byte) bool {
	if len(b) == 0 || !utf8.Valid(b) {
		return false
	}
	for _, c := range b {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' || c == 0x7f {
			return false
		}
	}
	return true
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
