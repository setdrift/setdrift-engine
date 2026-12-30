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
	"regexp"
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
	// rep replaces every way a secret-looking key is written with its stand-in, nil when none is
	rep   *strings.Replacer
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

// secretKey tells if a Kubernetes key looks like a secret, its domain or its name, each judged as a name of its own (secretKeyPart below)
func secretKey(k string) bool {
	return slices.ContainsFunc(strings.Split(k, "/"), secretKeyPart)
}

// volumeID matches an id a cluster or a cloud makes for a volume, a claim or a snapshot, under any domain, which names an object rather than
// holding a secret: a claim's volume pvc-<uuid>, which every CSI driver names its disks after, a snapshot's content snapcontent-<uuid>,
// and an AWS volume, snapshot, EFS file system or access point, vol-, snap-, fs- or fsap- then 8 or 17 hex digits
var volumeID = regexp.MustCompile(`^(?:(?:pvc|snapcontent)-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|(?:vol|snap|fs|fsap)-(?:[0-9a-f]{8}|[0-9a-f]{17}))$`)

// secretKeyPart tells if a key's domain or name looks like a secret, as secretLabel in label.go judges a name, but for a volume's id,
// which is kept, like the name of kubernetes.io/pvc-<uuid> or ebs.csi.aws.com/vol-<id>, while any other secret-looking part is hidden
func secretKeyPart(p string) bool { return !volumeID.MatchString(p) && secretLabel(p) }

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
	// the longest first, so a key that holds another, or starts with it, is replaced whole
	var pairs []string
	for _, f := range slices.SortedFunc(maps.Keys(forms), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		pairs = append(pairs, f, forms[f])
	}
	h.rep = strings.NewReplacer(pairs...)
}

// KeyForms are the ways other packages write a key in text, each registered by its package, like shellmd.TextCell for a Markdown table cell
// theyre registered rather than called, as shellmd builds on a package that uses redact
var KeyForms []func(string) string

// keyForms gives back each way a key is written in text, as it is, as a JSON pointer writes it, inside a JSON string and in a Markdown table cell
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
	if parts := strings.Split(k, "/"); len(parts) > 1 {
		for _, p := range parts {
			if secretKeyPart(p) {
				forms = append(forms, p)
			}
		}
	}
	slices.Sort(forms)
	return slices.Compact(forms)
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
	return rep.Replace(s)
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
