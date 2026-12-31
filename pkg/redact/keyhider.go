// hides every key that looks like a secret in what SetDrift writes for people, a README, a decisions file, a report, its output and its errors
// its applied where the text is written, so no line that names a key has to remember to, the manifests and patches that carry the keys to a cluster are written apart
// a key's stand-in is redacted-key-N, N from a hash of the key keyed by the output's salt, so adding a key never renumbers another, short of two keys hashing to one number, and each key has one stand-in across the whole output
// the salt belongs to the output, an export makes it from its cluster's identity (pkg/emit/kustomize/hidekeys.go), so a later translate or verify of it shows the same stand-ins, and a stand-in is no plain hash of its key, which anyone could check a guess against

package redact

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"maps"
	"net/url"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// KeyHider gives each key that looks like a secret its stand-in, and hides them in text
// its safe to use from more than one goroutine, keys can be added after it hides, the next text it hides holds them too
type KeyHider struct {
	salt []byte
	mu   sync.Mutex
	// keys are the keys added, with whether each looks like a secret
	keys map[string]bool
	// stands gives each secret-looking key its stand-in, worked out again when a key is added
	stands map[string]string
	// rep replaces every way a secret-looking key is written with its stand-in, whole tokens only, nil when none is
	rep   *formReplacer
	dirty bool
}

// standInDigits is how many digits a stand-in's number has, a hash of the key, a key whose number another key has takes the next free one
const standInDigits = 6

// NewKeyHider takes the output's salt, like an export's, and gives back a KeyHider with no keys
func NewKeyHider(salt string) *KeyHider {
	return &KeyHider{salt: []byte(salt), keys: map[string]bool{}}
}

// AddObject adds every key in an object that a text could show, at any depth
// thats every map's keys, like annotations, labels, data, a selector's and a StorageClass's parameters, the values of fields named key, like a taint's or a selector term's, and the finalizers
// a nil KeyHider adds none
func (h *KeyHider) AddObject(obj map[string]any) {
	if h == nil {
		return
	}
	// invoking objectKeys to find them, its defined below
	objectKeys(obj, "", h.AddKey)
}

// AddManifest adds every key in an object written as JSON, as AddObject does, JSON that isnt an object holds none
func (h *KeyHider) AddManifest(js string) {
	var obj map[string]any
	if h != nil && json.Unmarshal([]byte(js), &obj) == nil {
		h.AddObject(obj)
	}
}

// objectKeys takes part of an object and the field it sits under, and calls add with each name in it that's a key
func objectKeys(v any, field string, add func(string)) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			add(k)
			objectKeys(child, k, add)
		}
	case []any:
		for _, item := range x {
			objectKeys(item, field, add)
		}
	case string:
		if field == "key" || field == "finalizers" {
			add(x)
		}
	}
}

// AddKey adds one key, judged by its domain and its name apart (secretKey below)
func (h *KeyHider) AddKey(k string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.keys[k]; ok {
		return
	}
	// invoking secretKey to judge it, its defined below
	secret := secretKey(k)
	h.keys[k] = secret
	h.dirty = h.dirty || secret
}

// secretKey tells if a Kubernetes key looks like a secret, whole or in any run of its parts, as Labeler.Key judges it (secretLabel in label.go)
// a key can hold slashes in its secret, like an AWS secret access key, so its never split on them and judged a piece at a time
// a volume's id in it, like the name of kubernetes.io/pvc-<uuid> or ebs.csi.aws.com/vol-<id>, is kept, see partGroups in label.go
func secretKey(k string) bool { return secretLabel(k) }

// StandIn gives back a key's stand-in and true, or the key and false when it wasnt added or doesnt look like a secret
func (h *KeyHider) StandIn(k string) (string, bool) {
	if h == nil {
		return k, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	// invoking build to number the keys, its defined below
	h.build()
	s, ok := h.stands[k]
	if !ok {
		return k, false
	}
	return s, true
}

// keyNumber gives a key's number, from a hash of it keyed by the salt
func (h *KeyHider) keyNumber(k string) (n uint64, sum []byte) {
	m := hmac.New(sha256.New, h.salt)
	m.Write([]byte(k))
	sum = m.Sum(nil)
	low, span := standInRange()
	return low + binary.BigEndian.Uint64(sum[:8])%span, sum
}

// standInRange gives the lowest stand-in number and how many there are, every number with standInDigits digits, never starting with 0
func standInRange() (low, span uint64) {
	low = 1
	for range standInDigits - 1 {
		low *= 10
	}
	return low, 9 * low
}

// build gives each secret-looking key its stand-in and makes the replacer, when a key was added since
// the keys are numbered by their hashes, the lowest hash keeps a number two keys share and the other takes the next free one, so the same keys always get the same numbers
func (h *KeyHider) build() {
	if !h.dirty && h.stands != nil {
		return
	}
	h.dirty = false
	type numbered struct {
		key string
		n   uint64
		sum []byte
	}
	var ks []numbered
	for k, secret := range h.keys {
		if secret {
			n, sum := h.keyNumber(k)
			ks = append(ks, numbered{k, n, sum})
		}
	}
	slices.SortFunc(ks, func(a, b numbered) int { return cmp.Or(bytes.Compare(a.sum, b.sum), strings.Compare(a.key, b.key)) })
	taken := map[uint64]bool{}
	h.stands = map[string]string{}
	forms := map[string]string{}
	low, span := standInRange()
	for _, k := range ks {
		n := k.n
		for taken[n] {
			// the next number, back to the lowest after the highest, so every number keeps standInDigits digits
			n = low + (n-low+1)%span
		}
		taken[n] = true
		stand := standIn + "-" + strconv.FormatUint(n, 10)
		h.stands[k.key] = stand
		// invoking keyForms for each way the key is written, its defined below
		for _, f := range keyForms(k.key) {
			// a form two keys share, like the name of two keys under different domains, is the stand-in of the first
			if _, ok := forms[f]; !ok {
				forms[f] = stand
			}
		}
	}
	h.rep = nil
	if len(forms) == 0 {
		return
	}
	// invoking newFormReplacer to replace each form as a whole token, its defined below
	h.rep = newFormReplacer(forms)
}

// formReplacer replaces each form of a key with its stand-in where the form is a whole token, never inside a longer name
// so a key <uuid> or abc never rewrites the claim data-<uuid> or the file abc-x.yaml, a name restore reads from disk as written (keyBound below)
type formReplacer struct {
	// byFirst holds the forms by their first byte, each list longest first, so a key that holds another, or starts with it, is replaced whole
	byFirst map[byte][]formPair
}

// formPair is a form and its stand-in
type formPair struct{ form, stand string }

// newFormReplacer takes each form and its stand-in and gives back the replacer, nil when there are none
func newFormReplacer(forms map[string]string) *formReplacer {
	if len(forms) == 0 {
		return nil
	}
	r := &formReplacer{byFirst: map[byte][]formPair{}}
	for _, f := range slices.SortedFunc(maps.Keys(forms), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		if f != "" {
			r.byFirst[f[0]] = append(r.byFirst[f[0]], formPair{f, forms[f]})
		}
	}
	return r
}

// tokenByte tells if a byte joins a token to the next, a letter, a digit, - _ or +, so a form with one of them either side is inside a longer name
// a dot, a slash, a quote, = or a space ends a token, so a key in a path, a sentence or key=value is still found
func tokenByte(c byte) bool { return alnum(c) || c == '-' || c == '_' || c == '+' }

// keyBound tells if the range from i to j of s, a form f, is a whole token, no byte that joins a token on either side of it
func keyBound(s string, i, j int) bool {
	return (i == 0 || !tokenByte(s[i-1]) || !tokenByte(s[i])) && (j == len(s) || !tokenByte(s[j]) || !tokenByte(s[j-1]))
}

// replace gives back s with each form that is a whole token as its stand-in, the longest form that fits first
func (r *formReplacer) replace(s string) string {
	workcount.Add(len(s))
	var b strings.Builder
	last := 0
	for i := 0; i < len(s); {
		found := false
		// going through the forms that start with this byte, longest first
		for _, p := range r.byFirst[s[i]] {
			if strings.HasPrefix(s[i:], p.form) && keyBound(s, i, i+len(p.form)) {
				b.WriteString(s[last:i])
				b.WriteString(p.stand)
				i += len(p.form)
				last, found = i, true
				break
			}
		}
		if !found {
			i++
		}
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

// KeyForms are the ways other packages write a key in text, each registered by its package, like shellmd.TextCell for a Markdown table cell
// theyre registered rather than called, as shellmd builds on a package that uses redact
var KeyForms []func(string) string

// keyForms gives back each way a key is written in text, as it is, as a JSON pointer writes it, inside a JSON string, escaped for a URL and in a Markdown table cell
// and for a key whose domain or name alone looks like a secret, that part too, like the name of acme.com/<key>, so a text that shows the part shows its stand-in
func keyForms(k string) []string {
	forms := []string{k, strings.ReplaceAll(strings.ReplaceAll(k, "~", "~0"), "/", "~1")}
	// going through the forms other packages write a key in, like shellmd's Markdown table cell
	for _, f := range KeyForms {
		forms = append(forms, f(k))
	}
	if b, err := json.Marshal(k); err == nil {
		forms = append(forms, string(b[1:len(b)-1]))
	}
	// a key escaped for a URL's query or path, as a form matches only a whole token, a key's piece inside acme.com%2F<key> isnt found alone
	forms = append(forms, url.QueryEscape(k), url.PathEscape(k))
	// invoking keyPieces for the pieces of the key a text can show apart, its defined below
	forms = append(forms, keyPieces(k)...)
	slices.Sort(forms)
	return slices.Compact(forms)
}

// keyPieces gives back each piece of a key, cut at its slashes, that a text can show apart from the rest and that holds a range of the key that looks like a secret
// thats the piece before or after each slash, like the domain or the name of acme.com/<key>, and the slashes' pieces around the run alone, like a secret access key of acme.com/a/<key>
func keyPieces(k string) []string {
	workcount.Add(len(k))
	// checking if it has a slash, if not the key whole is its only piece
	if !strings.Contains(k, "/") {
		return nil
	}
	var cuts []int
	for i := range len(k) {
		if k[i] == '/' {
			cuts = append(cuts, i)
		}
	}
	var pieces []string
	// invoking keySpans for the ranges of the key that look like a secret, its defined in label.go, the key was judged and paid for already by secretKey
	for _, run := range keySpans(k) {
		start, end := 0, len(k)
		for _, c := range cuts {
			if c < run[0] {
				start = c + 1
				// the piece after this slash, to the end, holds the run
				pieces = append(pieces, k[c+1:])
			}
			if c >= run[1] {
				// the piece before this slash, from the start, holds the run
				pieces = append(pieces, k[:c])
				end = min(end, c)
			}
		}
		pieces = append(pieces, k[start:end])
	}
	return pieces
}

// Hide gives back a text with every secret-looking key added, in any of its forms, as its stand-in
func (h *KeyHider) Hide(s string) string {
	if h == nil {
		return s
	}
	h.mu.Lock()
	h.build()
	rep := h.rep
	h.mu.Unlock()
	if rep == nil {
		return s
	}
	return rep.replace(s)
}

// HideMarkdown is Hide for a Markdown playbook, like RESTORE.md, that keeps its commands and paths as written
// a fenced block and an inline code span are what a reader runs or opens, so theyre kept, they name the files, objects and keys on disk, the prose around them is hidden
func (h *KeyHider) HideMarkdown(s string) string {
	workcount.Add(len(s))
	if h == nil {
		return s
	}
	var b strings.Builder
	var prose, block strings.Builder
	fence := ""
	// going through the lines, a fenced block's kept, the prose between blocks is hidden whole, so an inline code span can run across lines
	for _, line := range strings.SplitAfter(s, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		switch {
		case fence != "":
			block.WriteString(line)
			// checking if it closes the block, a run of the fence's character as long or longer and nothing else, if so the block is kept as written
			if t := strings.TrimRight(trimmed, " \r\n"); strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]) == "" {
				b.WriteString(block.String())
				block.Reset()
				fence = ""
			}
		case strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~"):
			// invoking hideProse for the prose before the block, its defined below
			b.WriteString(h.hideProse(prose.String()))
			prose.Reset()
			c := trimmed[:1]
			fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, c))]
			block.WriteString(line)
		default:
			prose.WriteString(line)
		}
	}
	// a block never closed is no command, its hidden as prose, so a stray fence cant keep the rest of the text as it is
	b.WriteString(h.Hide(block.String()))
	b.WriteString(h.hideProse(prose.String()))
	return b.String()
}

// hideProse hides the keys in Markdown prose, keeping each inline code span, a run of backticks to the next run as long, as it is
func (h *KeyHider) hideProse(s string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '`')
		if i < 0 {
			break
		}
		n := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		// invoking closingTicks for the run that closes it, its defined below
		end := closingTicks(s[i+n:], n)
		if end < 0 {
			// an opening run with no close is text, hidden with what follows
			b.WriteString(h.Hide(s[:i+n]))
			s = s[i+n:]
			continue
		}
		b.WriteString(h.Hide(s[:i]))
		b.WriteString(s[i : i+n+end+n])
		s = s[i+n+end+n:]
	}
	b.WriteString(h.Hide(s))
	return b.String()
}

// closingTicks gives back where the run of exactly n backticks that closes a code span starts in s, or -1
func closingTicks(s string, n int) int {
	for at := 0; at < len(s); {
		i := strings.IndexByte(s[at:], '`')
		if i < 0 {
			return -1
		}
		i += at
		m := len(s[i:]) - len(strings.TrimLeft(s[i:], "`"))
		if m == n {
			return i
		}
		at = i + m
	}
	return -1
}

// HideBytes is Hide for bytes
func (h *KeyHider) HideBytes(b []byte) []byte {
	if h == nil {
		return b
	}
	return []byte(h.Hide(string(b)))
}

// Writer gives back a writer that hides keys in what its given, then writes it to w
// each write is hidden whole, as a line or message is written in one, a key split between two writes isnt found
func (h *KeyHider) Writer(w io.Writer) io.Writer {
	return hidingWriter{h: h, w: w}
}

// hidingWriter is what Writer gives back
type hidingWriter struct {
	h *KeyHider
	w io.Writer
}

// Write hides keys in p and writes it, giving back len(p) when the hidden text was written whole, as a writer must, its length can differ
func (w hidingWriter) Write(p []byte) (int, error) {
	if _, err := w.w.Write(w.h.HideBytes(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
