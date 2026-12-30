// finds a reported value again after the object drifted, by what it is and what is beside it, not where it was, and blanks it
// a report carries a mark, keyed hashes of the value and of each drifting step's anchor, like the flag before an arg or an item's name, under a key only the cluster's ingest and agent hold
// the agent before it sends, and the platform on receipt and when it rewrites what it stored, all blank through BlankResourceFound, so they give the same bytes and the same hash
// a drifting step it cant find again blanks every field of its container, each with a record of its own, fail closed

package redact

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"hash"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// domains keep a value's hash and an anchor's hash apart, so a value that reads like a neighbor's anchor never matches it
const (
	markValueDomain  = "setdrift-reported-value\x00"
	markAnchorDomain = "setdrift-reported-anchor\x00"
)

// identityFields are the fields that name a list's map item apart from its position, the first one an item has is its anchor
var identityFields = []string{"name", "key", "id"}

// marker hashes under one cluster's mark key
type marker struct {
	h hash.Hash
}

// newMarker gives back a marker for key, nil for an empty key
func newMarker(key []byte) *marker {
	if len(key) == 0 {
		return nil
	}
	return &marker{h: hmac.New(sha256.New, key)}
}

// sum gives back the keyed hash of s in domain, hex
func (m *marker) sum(domain, s string) string {
	m.h.Reset()
	m.h.Write([]byte(domain))
	m.h.Write([]byte(s))
	return hex.EncodeToString(m.h.Sum(nil))
}

// match tells if s hashes to want in domain
func (m *marker) match(domain, s, want string) bool {
	return want != "" && hmac.Equal([]byte(m.sum(domain, s)), []byte(want))
}

// MarkReported takes a manifest and a reported value's steps, as ingest stores them, and gives back the value's mark under key
// false when there is no key, the steps dont reach a value there or the value is blanked already, a value with no mark is found the fail-closed way
func MarkReported(manifestJSON string, keys []string, key []byte) (*agentprotocol.ReportedMark, bool) {
	m := newMarker(key)
	if m == nil || !ValidReportedKeys(keys) {
		return nil, false
	}
	root, err := decodeManifest(manifestJSON)
	if err != nil {
		return nil, false
	}
	anchors := make([]string, len(keys))
	anchoredAny := false
	v := root
	// going down the steps as written, a stand-in resolved by its numbering, keeping each drifting step's anchor
	for i, k := range keys {
		switch c := v.(type) {
		case map[string]any:
			if k[:2] != "f:" {
				return nil, false
			}
			name := mapKey(c, k[2:])
			x, ok := c[name]
			if !ok {
				return nil, false
			}
			if drifts(k) {
				anchors[i], anchoredAny = m.sum(markAnchorDomain, "f:"+name), true
			}
			v = x
		case []any:
			j := index(c, k)
			if j < 0 {
				return nil, false
			}
			if drifts(k) {
				if a := anchorAt(c, j, k[:2]); a != "" {
					anchors[i], anchoredAny = m.sum(markAnchorDomain, a), true
				}
			}
			v = c[j]
		default:
			return nil, false
		}
	}
	mark := &agentprotocol.ReportedMark{}
	if anchoredAny {
		mark.Anchors = anchors
	}
	// checking if the value is a string, if so its found by its hash wherever it moved, a value blanked already has nothing to find
	if s, ok := v.(string); ok {
		if blanked(s) {
			return nil, false
		}
		mark.Sum = m.sum(markValueDomain, s)
	}
	return mark, true
}

// BlankFound is BlankResourceFound for every object of s each value is about, and gives back how many fields it blanked
func BlankFound(s *snapshotv1alpha1.Snapshot, values []agentprotocol.ReportedValue, key []byte) (int, error) {
	n := 0
	var firstErr error
	// going through the values in order, then the objects, the way the platform's rewrite goes, so every side blanks in the same order
	for _, v := range values {
		for _, r := range s.GetResources() {
			if !ReportedMatches(v, r) {
				continue
			}
			c, err := BlankResourceFound(r, v, key)
			// keeping the first error and going on, one bad manifest doesnt keep the rest from being blanked
			if err != nil && firstErr == nil {
				firstErr = err
			}
			n += c
		}
	}
	return n, firstErr
}

// BlankResourceFound blanks every field of r the reported value v means now, and gives back how many it blanked
// those are the steps as written when none can drift, each place a drifting step's anchor is found, and each string anywhere in r whose hash is the mark's
// a drifting step it cant find again, with no mark, no key or no anchor that matches, blanks every field of its container instead
// each field blanked gets a record of its own, its path written by RecordPath
func BlankResourceFound(r *snapshotv1alpha1.Resource, v agentprotocol.ReportedValue, key []byte) (int, error) {
	if !ValidReportedKeys(v.Keys) {
		return 0, nil
	}
	root, err := decodeManifest(r.GetManifestJson())
	if err != nil {
		return 0, errReportedDecode
	}
	// invoking locate for the fields, its defined below
	fields := locate(root, v, newMarker(key))
	if len(fields) == 0 {
		return 0, nil
	}
	// writing each field's path before any is blanked, the names are what number them
	paths := make([]string, len(fields))
	for i, f := range fields {
		paths[i] = RecordPath(root, f)
	}
	group := APIGroup(r.GetApiVersion())
	n := 0
	for i, f := range fields {
		stand := Placeholder
		// a ConfigMap's binaryData holds base64, so the placeholder goes in as base64 too
		if f[0] == "f:binaryData" {
			stand = placeholderBase64
		}
		// invoking setReported to put the placeholder at the field, its defined in reported.go
		old, ok := setReported(root, f, stand)
		if !ok {
			continue
		}
		n++
		// checking if the value can move into a Secret and used $(VAR) or $$, the way markExpands judges it in moved.go, if so the export keeps it in place
		_, movable := Movable(group, r.GetKind(), paths[i])
		s, isString := old.(string)
		record(r, paths[i], movable && isString && Expands(s))
	}
	if n == 0 {
		return 0, nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// writing it the way pkg/snapshot writes every manifest, without HTML escaping and without the newline Encode adds
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return 0, err
	}
	r.ManifestJson = string(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	// checking if the object records a hash, if so its recomputed the way pkg/snapshot.ObjectSHA256 does
	if r.GetSha256() != "" {
		sum := sha256.Sum256([]byte(r.GetManifestJson()))
		r.Sha256 = hex.EncodeToString(sum[:])
	}
	return n, nil
}

// record adds a secret value redaction for path to r, once per path
func record(r *snapshotv1alpha1.Resource, path string, expands bool) {
	for _, red := range r.GetRedactions() {
		if red.GetPath() == path && red.GetReason() == snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE {
			red.Expands = red.Expands || expands
			return
		}
	}
	r.Redactions = append(r.Redactions, &snapshotv1alpha1.Redaction{Path: path, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE, Expands: expands})
}

// RecordPath writes the field steps reach in root the one way every record names it
// a secret-looking key or item name is its stand-in numbered among its siblings, as ReportedKeys gives it, written as diff writes paths, data["redacted-key-2"] or containers[web].args[2]
func RecordPath(root any, steps []string) string {
	// invoking ReportedKeys, stepPath and SafePath, SafePath judges what is left once more, theyre defined in reported.go, below and in label.go
	return SafePath(stepPath(ReportedKeys(root, steps)))
}

// decodeManifest decodes a manifest keeping numbers as written, so only the blanked field changes
func decodeManifest(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var root any
	err := dec.Decode(&root)
	return root, err
}

// placeholderBase64 is the placeholder binaryData holds
var placeholderBase64 = base64.StdEncoding.EncodeToString([]byte(Placeholder))

// blanked tells if a string is the placeholder already, as text or as base64
func blanked(s string) bool {
	return s == Placeholder || s == placeholderBase64
}

// drifts tells if a step can name another field once the manifest changes, an index or a stand-in
func drifts(k string) bool {
	return k[:2] == "i:" || ((k[:2] == "f:" || k[:2] == "n:") && standInShape.MatchString(k[2:]))
}

// anchorAt gives back the text that names item j of l apart from its position, empty when nothing does
// an item an n: step names is its name, a map item its first identity field, a string or number the item before it, or after it when its first
func anchorAt(l []any, j int, kind string) string {
	if m, ok := l[j].(map[string]any); ok {
		if kind == "n:" {
			if n, ok := m["name"].(string); ok {
				return "n:" + n
			}
			return ""
		}
		for _, f := range identityFields {
			if s, ok := m[f].(string); ok && s != "" {
				return "m:" + f + "=" + s
			}
		}
		return ""
	}
	if kind == "n:" {
		return ""
	}
	switch {
	case j > 0:
		return "p:" + canonical(l[j-1])
	case len(l) > 1:
		return "x:" + canonical(l[1])
	}
	return "o:"
}

// canonical writes a value as JSON, map keys sorted, so a neighbor reads the same on every side
func canonical(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// at is one value reached and the concrete steps that reach it
type at struct {
	v     any
	steps []string
	// loose is the container blanked whole when the value reached isnt the one reported, set at a drifting step with no anchor to check it by
	loose []string
	// rest is the reported steps after loose's container
	rest []string
}

// locate gives back the concrete steps of every field of root the reported value means, sorted, each once
func locate(root any, v agentprotocol.ReportedValue, m *marker) [][]string {
	var mark *agentprotocol.ReportedMark
	// checking if the value is marked and theres a key, if not every drifting step blanks its container
	if m != nil && v.Mark != nil {
		mark = v.Mark
	}
	var anchors []string
	if mark != nil && len(mark.Anchors) == len(v.Keys) {
		anchors = mark.Anchors
	}
	var fields [][]string
	var whole []at
	front := []at{{v: root}}
	// going down the steps, a drifting step followed by its anchor
	for i, k := range v.Keys {
		var next []at
		for _, f := range front {
			// checking if the step can drift, if not its followed as written
			if !drifts(k) {
				if x, ok := child(f.v, k); ok {
					next = append(next, at{v: x, steps: append(slices.Clone(f.steps), k), loose: f.loose, rest: f.rest})
				}
				continue
			}
			// checking if the step has an anchor, if so every item whose anchor matches is one, and none blanks the container
			if anchors != nil && anchors[i] != "" {
				// invoking anchoredItems, its defined below
				found := anchoredItems(f.v, k, anchors[i], m)
				if len(found) == 0 {
					whole = append(whole, at{steps: f.steps, rest: v.Keys[i+1:]})
				}
				for _, c := range found {
					next = append(next, at{v: c.v, steps: append(slices.Clone(f.steps), c.steps...), loose: f.loose, rest: f.rest})
				}
				continue
			}
			x, ok := child(f.v, k)
			// checking if theres a value hash to check the field by, if not, or the step reaches nothing, the container is blanked
			if mark == nil || mark.Sum == "" || !ok {
				whole = append(whole, at{steps: f.steps, rest: v.Keys[i+1:]})
				continue
			}
			c := at{v: x, steps: append(slices.Clone(f.steps), concrete(f.v, k)), loose: f.loose, rest: f.rest}
			if c.loose == nil {
				c.loose, c.rest = slices.Clone(f.steps), v.Keys[i+1:]
			}
			next = append(next, c)
		}
		front = next
	}
	for _, f := range front {
		// checking a value reached past a step with no anchor, its the reported one when its hash is the mark's or its blanked already
		if f.loose != nil {
			s, ok := f.v.(string)
			if !ok || !(blanked(s) || m.match(markValueDomain, s, mark.Sum)) {
				whole = append(whole, at{steps: f.loose, rest: f.rest})
				continue
			}
		}
		fields = append(fields, f.steps)
	}
	// invoking findSum for every string in the object whose hash is the mark's, its defined below
	if mark != nil && mark.Sum != "" {
		findSum(root, nil, m, mark.Sum, &fields)
	}
	// invoking container and expand for every field of each container blanked whole, theyre defined below
	for _, w := range whole {
		expand(container(root, w.steps), w.steps, w.rest, &fields)
	}
	// sorting and keeping each field once, so every side blanks the same fields in the same order
	slices.SortFunc(fields, func(a, b []string) int { return slices.Compare(a, b) })
	return slices.CompactFunc(fields, slices.Equal)
}

// anchoredItems gives back each item of v whose anchor for step k hashes to want, with its concrete step
func anchoredItems(v any, k, want string, m *marker) []at {
	var out []at
	switch c := v.(type) {
	case map[string]any:
		if k[:2] != "f:" {
			return nil
		}
		for _, key := range sortedKeys(c) {
			if m.match(markAnchorDomain, "f:"+key, want) {
				out = append(out, at{v: c[key], steps: []string{"f:" + key}})
			}
		}
	case []any:
		for j, it := range c {
			a := anchorAt(c, j, k[:2])
			if a == "" || !m.match(markAnchorDomain, a, want) {
				continue
			}
			step := "i:" + strconv.Itoa(j)
			if k[:2] == "n:" {
				step = "n:" + a[2:]
			}
			out = append(out, at{v: it, steps: []string{step}})
		}
	}
	return out
}

// concrete gives back step k as the step to its value in v now, a stand-in as the name it stands for
func concrete(v any, k string) string {
	switch c := v.(type) {
	case map[string]any:
		return "f:" + mapKey(c, k[2:])
	case []any:
		if k[:2] == "n:" {
			return "n:" + itemName(itemNames(c), k[2:])
		}
	}
	return k
}

// findSum adds to fields every string under v whose hash is want, steps the path to v
func findSum(v any, steps []string, m *marker, want string, fields *[][]string) {
	switch c := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(c) {
			findSum(c[k], append(slices.Clone(steps), "f:"+k), m, want, fields)
		}
	case []any:
		for j, it := range c {
			findSum(it, append(slices.Clone(steps), "i:"+strconv.Itoa(j)), m, want, fields)
		}
	case string:
		if len(steps) > 0 && m.match(markValueDomain, c, want) {
			*fields = append(*fields, steps)
		}
	}
}

// container gives back the value steps reach in root, nil when they reach nothing
func container(root any, steps []string) any {
	v := root
	for _, k := range steps {
		x, ok := child(v, k)
		if !ok {
			return nil
		}
		v = x
	}
	return v
}

// expand adds to fields the fields of container c, at steps, the reported steps rest reach from any of its items, each drifting step in rest taken as every item
// a value whose shape changed, a string where rest goes on, is a field too
func expand(c any, steps, rest []string, fields *[][]string) {
	switch x := c.(type) {
	case map[string]any:
		for _, k := range sortedKeys(x) {
			follow(x[k], append(slices.Clone(steps), "f:"+k), rest, fields)
		}
	case []any:
		for j, it := range x {
			follow(it, append(slices.Clone(steps), "i:"+strconv.Itoa(j)), rest, fields)
		}
	case nil:
	default:
		leaves(c, steps, fields)
	}
}

// follow goes down rest from v, at steps, and adds the fields reached
func follow(v any, steps, rest []string, fields *[][]string) {
	switch v.(type) {
	case map[string]any, []any:
	default:
		// a string or number is a field, whatever steps were left
		leaves(v, steps, fields)
		return
	}
	if len(rest) == 0 {
		leaves(v, steps, fields)
		return
	}
	k := rest[0]
	if drifts(k) {
		expand(v, steps, rest[1:], fields)
		return
	}
	if x, ok := child(v, k); ok {
		follow(x, append(slices.Clone(steps), concrete(v, k)), rest[1:], fields)
	}
}

// leaves adds to fields every string or number at or under v, at steps, that isnt blanked already
func leaves(v any, steps []string, fields *[][]string) {
	switch c := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(c) {
			leaves(c[k], append(slices.Clone(steps), "f:"+k), fields)
		}
	case []any:
		for j, it := range c {
			leaves(it, append(slices.Clone(steps), "i:"+strconv.Itoa(j)), fields)
		}
	case string:
		if len(steps) > 0 && !blanked(c) {
			*fields = append(*fields, steps)
		}
	case json.Number:
		if len(steps) > 0 {
			*fields = append(*fields, steps)
		}
	}
}

// sortedKeys gives back a map's keys in order, so the fields blanked are the same each time
func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// plainStep matches a map key a path shows after a dot, any other is quoted in brackets, as diff writes paths
var plainStep = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// stepPath writes steps as a path for people, data.DB_URL or containers[web].args[2]
func stepPath(keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		name := k[2:]
		switch {
		case k[:2] != "f:":
			b.WriteString("[" + name + "]")
		case !plainStep.MatchString(name):
			b.WriteString("[" + strconv.Quote(name) + "]")
		default:
			if b.Len() > 0 {
				b.WriteString(".")
			}
			b.WriteString(name)
		}
	}
	return b.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
