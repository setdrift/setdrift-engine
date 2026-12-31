// finds a reported value again after the object drifted, by what it is and what is beside it, not where it was, and blanks it
// a report carries a mark, keyed hashes of the value and of each drifting step's anchor, like the flag before an arg or an item's name, under a key only the cluster's ingest and agent hold
// the agent before it sends, and the platform on receipt and when it rewrites what it stored, all blank an object through BlankObjectFound with every value about it at once, so they give the same bytes and the same hash whatever order the values come in
// a value with no mark follows its steps as written while they reach a string, a drifting step it cant find again blanks the strings of its container instead, each with a record of its own and a Fallback naming the container
// a value whose mark cant be trusted, unverifiable or malformed, is never safer to have marked than not: every field its steps could name is blanked, then every string of the object but its identity fields and label maps, one Fallback for the object
// a verified empty mark tells nothing about the value, so its value is followed as one with no mark, every Fallback giving the reason mark-empty

package redact

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"hash"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// domains keep a value's hash and an anchor's hash apart, so a value that reads like a neighbor's anchor never matches it
const (
	markValueDomain  = "setdrift-reported-value\x00"
	markAnchorDomain = "setdrift-reported-anchor\x00"
	markCheckDomain  = "setdrift-reported-check\x00"
)

// MarkKeySize is how long a cluster's mark key is, a key of any other length marks nothing and checks no mark
const MarkKeySize = 32

// why a container was blanked whole, or left, a Fallback's Reason
const (
	// FallbackUnmarked is a value with no mark whose steps no longer reach a string, or a marked value's, the floor a mark is held to
	FallbackUnmarked = "unmarked-steps-moved"
	// FallbackAnchorGone is a drifting step whose item is gone, the value found elsewhere or not a string
	FallbackAnchorGone = "anchor-gone"
	// FallbackValueChanged is a drifting step with nothing beside it to name it, that reaches another value or none
	FallbackValueChanged = "value-changed"
	// FallbackMarkNotFound is a marked value its mark found nowhere, its form changed or it was removed, so its steps are followed as written, as with no mark
	FallbackMarkNotFound = "mark-not-found"
	// FallbackLabelsKept is a container that is a label map, left as it is so a selector still matches its pod template
	FallbackLabelsKept = "labels-kept"
	// FallbackMarkUnverifiable is a marked value whose mark cant be checked with the key at hand, no key, a key of the wrong length, or another key than the one that made it, a stale or rotated key or another cluster's
	FallbackMarkUnverifiable = "mark-unverifiable"
	// FallbackMarkMalformed is a mark that isnt one MarkReported makes, a hash that isnt hex of its length or anchors that dont match the steps
	FallbackMarkMalformed = "mark-malformed"
	// FallbackMarkEmpty is a mark with nothing to find the value by, one the platform made when the copy reported from was gone or didnt hold the field, its value followed as one with no mark when the mark checks
	FallbackMarkEmpty = "mark-empty"
)

// identityFields are the fields that name a list's map item apart from its position, the first one an item has is its anchor
var identityFields = []string{"name", "key", "id"}

// labelSteps are the label maps a fallback never blanks, a pod template's labels have to stay what its selector matches
// only a map under one of these keys is a label map, a string or a list named selector or labels is blanked like any other field
var labelSteps = map[string]bool{"f:labels": true, "f:matchLabels": true, "f:selector": true}

// labelMap tells if v, at step, is a label map
func labelMap(step string, v any) bool {
	_, isMap := v.(map[string]any)
	return isMap && labelSteps[step]
}

// throughLabelMap tells if steps from root pass through a label map
func throughLabelMap(root any, steps []string) bool {
	v := root
	for _, k := range steps {
		x, ok := child(v, k)
		if !ok {
			return false
		}
		if labelMap(k, x) {
			return true
		}
		v = x
	}
	return false
}

// identityAt tells if the string at steps from root is one a hash match alone never blanks, as blanking it breaks the object: its kind or apiVersion, its metadata name or namespace, a string of a selector,
// or a label's value under minToken long or one a selector of the object matches, a pod template's labels have to stay what its selector matches; a longer label value no selector holds is blanked
func identityAt(root any, steps []string) bool {
	switch {
	case len(steps) == 1 && objectIdentity[steps[0]]:
		return true
	case len(steps) == 2 && steps[0] == "f:metadata" && metadataIdentity[steps[1]]:
		return true
	}
	v := root
	for i, k := range steps {
		x, ok := child(v, k)
		if !ok {
			return false
		}
		if labelMap(k, x) {
			if k != "f:labels" {
				return true
			}
			val, ok := valueAt(x, steps[i+1:])
			return !ok || len(val) < minToken || selectorHolds(root, val)
		}
		v = x
	}
	return false
}

// valueAt gives back the string at steps from v
func valueAt(v any, steps []string) (string, bool) {
	for _, k := range steps {
		x, ok := child(v, k)
		if !ok {
			return "", false
		}
		v = x
	}
	s, ok := v.(string)
	return s, ok
}

// selectorHolds tells if a selector or matchLabels map anywhere in root holds the string val
func selectorHolds(root any, val string) bool {
	var walk func(v any, in bool) bool
	walk = func(v any, in bool) bool {
		switch c := v.(type) {
		case map[string]any:
			for k, x := range c {
				if walk(x, in || (k != "labels" && labelMap("f:"+k, x))) {
					return true
				}
			}
		case []any:
			for _, x := range c {
				if walk(x, in) {
					return true
				}
			}
		case string:
			return in && c == val
		}
		return false
	}
	return walk(root, false)
}

// WholeObjectPath is the Path of a Fallback that blanked every string of an object but its identity fields and label maps, a mark that couldnt be used
const WholeObjectPath = "(whole object)"

// objectIdentity are the top-level fields, and metadataIdentity the metadata fields, that name an object, the only strings a whole-object fallback keeps outside label maps
var (
	objectIdentity   = map[string]bool{"f:apiVersion": true, "f:kind": true}
	metadataIdentity = map[string]bool{"f:name": true, "f:namespace": true, "f:uid": true, "f:generateName": true, "f:resourceVersion": true, "f:creationTimestamp": true}
)

// marker hashes under one cluster's mark key
type marker struct {
	h hash.Hash
	// values counts the value hashes made, a test checks each string of an object is hashed once however many values are about it
	values int
	// scanBytes and scanEnds count the bytes the run scan hashes and the spans it ends, a test checks they grow linearly with the string
	scanBytes, scanEnds int
}

// newMarker gives back a marker for key, nil for a key that isnt MarkKeySize long
func newMarker(key []byte) *marker {
	if len(key) != MarkKeySize {
		return nil
	}
	return &marker{h: hmac.New(sha256.New, key)}
}

// sum gives back the keyed hash of s in domain, hex
func (m *marker) sum(domain, s string) string {
	if domain == markValueDomain {
		m.values++
	}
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
// false when there is no key, the steps dont reach a value there, or the value is blanked already and no step has an anchor, a value with no mark is followed as written
// a value blanked already gives a mark with its anchors and no hash, the platform marking again from a stored copy it blanked, after the key changed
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
				if a, _ := anchorAt(c, j, k[:2]); a != "" {
					anchors[i], anchoredAny = m.sum(markAnchorDomain, a), true
				}
			}
			v = c[j]
		default:
			return nil, false
		}
	}
	mark := &agentprotocol.ReportedMark{Check: m.sum(markCheckDomain, "")}
	if anchoredAny {
		mark.Anchors = anchors
	}
	// checking if the value is a string, if so its found by its hash wherever it moved, a value blanked already has nothing to find
	if s, ok := v.(string); ok {
		// checking if its blanked already, if so the anchors are all there is to find it by
		if blanked(s) {
			return mark, anchoredAny
		}
		mark.Sum = m.sum(markValueDomain, s)
	}
	return mark, true
}

// EmptyMark gives back a mark with nothing to find the value by, made under key so it can be checked, for a value whose copy reported from is gone or doesnt hold it, its drifting steps blank their container
// false for a key that isnt MarkKeySize long
func EmptyMark(key []byte) (*agentprotocol.ReportedMark, bool) {
	m := newMarker(key)
	if m == nil {
		return nil, false
	}
	return &agentprotocol.ReportedMark{Check: m.sum(markCheckDomain, "")}, true
}

// hexSum matches a hash as a mark holds it
var hexSum = regexp.MustCompile(`^[0-9a-f]{64}$`)

// checkMark gives back why mark cant be used to find a value with keys under m, empty when it can
// a mark is checked before anything is matched by it, a key it wasnt made under would match nothing, and a value that matches nothing would be taken for one removed
func checkMark(mark *agentprotocol.ReportedMark, keys []string, m *marker) string {
	if !checkMatches(mark.Check, m) {
		return FallbackMarkUnverifiable
	}
	if (mark.Sum != "" && !hexSum.MatchString(mark.Sum)) || (len(mark.Anchors) != 0 && len(mark.Anchors) != len(keys)) {
		return FallbackMarkMalformed
	}
	for _, a := range mark.Anchors {
		if a != "" && !hexSum.MatchString(a) {
			return FallbackMarkMalformed
		}
	}
	if mark.Sum == "" && len(mark.Anchors) == 0 {
		return FallbackMarkEmpty
	}
	return ""
}

// checkMatches tells if check is the one m makes, false with no marker
func checkMatches(check string, m *marker) bool {
	return m != nil && hexSum.MatchString(check) && hmac.Equal([]byte(m.sum(markCheckDomain, "")), []byte(check))
}

// MarkChecks tells if a mark's check was made under key, false for a key that isnt MarkKeySize long
// a mark that fails it is never used, the side that holds the value's source marks it again under key, the platform after a key changed
func MarkChecks(check string, key []byte) bool {
	return checkMatches(check, newMarker(key))
}

// Fallback is a container blanked whole, or left, because a reported value couldnt be found in it
type Fallback struct {
	// Kind, Namespace and Name are the object's
	Kind, Namespace, Name string
	// Value is the reported value's place in the list given
	Value int
	// Path is the container's path, as RecordPath writes it
	Path string
	// Reason is why, one of the Fallback constants
	Reason string
	// Fields is how many fields it blanked
	Fields int
}

// Found is what blanking found values did
type Found struct {
	// Fields is how many fields were blanked
	Fields int
	// Hits are the places in the list given of the values that blanked a field, each once, in order
	Hits []int
	// Fallbacks are the containers blanked whole, or left, because a value couldnt be found in them
	Fallbacks []Fallback
}

// BlankFound is BlankObjectFound for every object of s, with the values about it, and gives back what it did
func BlankFound(s *snapshotv1alpha1.Snapshot, values []agentprotocol.ReportedValue, key []byte) (Found, error) {
	var out Found
	var firstErr error
	hit := make([]bool, len(values))
	for _, r := range s.GetResources() {
		var mine []agentprotocol.ReportedValue
		var at []int
		for i, v := range values {
			if ReportedMatches(v, r) {
				mine, at = append(mine, v), append(at, i)
			}
		}
		if len(mine) == 0 {
			continue
		}
		f, err := BlankObjectFound(r, mine, key)
		// keeping the first error and going on, one bad manifest doesnt keep the rest from being blanked
		if err != nil && firstErr == nil {
			firstErr = err
		}
		out.Fields += f.Fields
		for _, h := range f.Hits {
			hit[at[h]] = true
		}
		for _, fb := range f.Fallbacks {
			fb.Value = at[fb.Value]
			out.Fallbacks = append(out.Fallbacks, fb)
		}
	}
	for i, h := range hit {
		if h {
			out.Hits = append(out.Hits, i)
		}
	}
	return out, firstErr
}

// BlankResourceFound is BlankObjectFound for one value, and gives back how many fields it blanked
func BlankResourceFound(r *snapshotv1alpha1.Resource, v agentprotocol.ReportedValue, key []byte) (int, error) {
	f, err := BlankObjectFound(r, []agentprotocol.ReportedValue{v}, key)
	return f.Fields, err
}

// BlankObjectFound blanks every field of r the reported values mean now, values all about r, and gives back what it did
// those are the steps as written when none can drift, each place a drifting step's anchor is found, and each string anywhere in r whose hash is a mark's
// every value is found against the same object, again after each round blanks, until a round blanks nothing, so the order of values never changes the bytes
// a drifting step it cant find again blanks the strings of its container last, each field blanked gets a record of its own, its path written by RecordPath
func BlankObjectFound(r *snapshotv1alpha1.Resource, values []agentprotocol.ReportedValue, key []byte) (Found, error) {
	return blankObject(r, values, newMarker(key))
}

// blankObject is BlankObjectFound under marker m, nil for no key
func blankObject(r *snapshotv1alpha1.Resource, values []agentprotocol.ReportedValue, m *marker) (Found, error) {
	var out Found
	var valid []int
	for i, v := range values {
		if ValidReportedKeys(v.Keys) {
			valid = append(valid, i)
		}
	}
	if len(valid) == 0 {
		return out, nil
	}
	root, err := decodeManifest(r.GetManifestJson())
	if err != nil {
		return out, errReportedDecode
	}
	// a second copy that isnt blanked, so every record's path is written against the object as it came
	orig, _ := decodeManifest(r.GetManifestJson())
	// invoking newSums so each string of the object is hashed once for every value, and its runs scanned for the values' hashes, its defined below
	ss := newSums(root, m, wantSums(values))
	group := APIGroup(r.GetApiVersion())
	hit := make([]bool, len(values))
	blank := func(f []string) bool {
		stand := Placeholder
		// a ConfigMap's binaryData holds base64, so the placeholder goes in as base64 too
		if f[0] == "f:binaryData" {
			stand = placeholderBase64
		}
		// invoking setReported to put the placeholder at the field, its defined in reported.go
		old, ok := setReported(root, f, stand)
		if !ok {
			return false
		}
		path := RecordPath(orig, f)
		// checking if the value can move into a Secret and used $(VAR) or $$, the way markExpands judges it in moved.go, if so the export keeps it in place
		_, movable := Movable(group, r.GetKind(), path)
		s, isString := old.(string)
		record(r, path, movable && isString && Expands(s))
		out.Fields++
		return true
	}
	var last []located
	// going round until a round blanks nothing, each round finding every value against the object as the round before left it
	for round := 0; round <= len(valid); round++ {
		last = make([]located, len(valid))
		for j, i := range valid {
			// invoking locate for the fields, its defined below
			last[j] = locate(root, values[i], m, ss)
		}
		// blanking the fields of every value together, sorted, so the records come in the same order whatever order the values came in
		var fields [][]string
		by := map[string][]int{}
		for j, l := range last {
			for _, f := range l.fields {
				k := strings.Join(f, "\x00")
				if by[k] == nil {
					fields = append(fields, f)
				}
				by[k] = append(by[k], valid[j])
			}
		}
		slices.SortFunc(fields, func(a, b []string) int { return slices.Compare(a, b) })
		changed := false
		for _, f := range fields {
			if blank(f) {
				changed = true
				for _, i := range by[strings.Join(f, "\x00")] {
					hit[i] = true
				}
			}
		}
		if !changed {
			break
		}
	}
	// blanking the containers no value could be found in, last and sorted, so a container blanked never hides a value found by its anchor
	type wholeOf struct {
		whole
		value int
		// also are the other values whose mark couldnt be used, the object's fallback blanks for them too
		also []int
	}
	var wholes []wholeOf
	seen := map[string]bool{}
	objectAt := map[string]int{}
	for j, l := range last {
		for _, w := range l.whole {
			k := strings.Join(w.steps, "\x00") + "\x01" + strings.Join(w.rest, "\x00") + "\x01" + strconv.FormatBool(w.object) + "\x01" + w.record
			// checking if its the object again, another value whose mark cant be used, if so its fields join the first's
			if i, ok := objectAt[k]; ok && w.object {
				wholes[i].fields = append(wholes[i].fields, w.fields...)
				wholes[i].also = append(wholes[i].also, valid[j])
				continue
			}
			if seen[k] {
				continue
			}
			if w.object {
				objectAt[k] = len(wholes)
			}
			seen[k] = true
			wholes = append(wholes, wholeOf{whole: w, value: valid[j]})
		}
	}
	slices.SortStableFunc(wholes, func(a, b wholeOf) int {
		// the whole object first, the containers after find nothing left in it
		if a.object != b.object {
			if a.object {
				return -1
			}
			return 1
		}
		if c := slices.Compare(a.steps, b.steps); c != 0 {
			return c
		}
		return slices.Compare(a.rest, b.rest)
	})
	shown := map[string]int{}
	for _, w := range wholes {
		path := RecordPath(orig, w.steps)
		if w.object {
			path = WholeObjectPath
		}
		if w.record != "" {
			path = w.record
		}
		fb := Fallback{Kind: r.GetKind(), Namespace: r.GetNamespace(), Name: r.GetName(), Value: w.value, Path: path, Reason: w.reason}
		// checking if the container is a label map, if so its left, a pod template's labels have to stay what its selector matches
		switch {
		case w.record != "":
			// named only, its value was blanked where its steps reach
		case !w.object && throughLabelMap(root, w.steps):
			fb.Reason = FallbackLabelsKept
		default:
			// the fields the steps could name first, by the names they name them by, before the object's strings blank those names
			var named, fields [][]string
			// invoking objectStrings, or container and expand, for the strings to blank, theyre defined below
			if w.object {
				named = w.fields
				objectStrings(root, &fields)
			} else {
				expand(container(root, w.steps), w.steps, w.rest, &fields)
			}
			for _, group := range [][][]string{named, fields} {
				slices.SortFunc(group, func(a, b []string) int { return slices.Compare(a, b) })
				for _, f := range slices.CompactFunc(group, slices.Equal) {
					if blank(f) {
						fb.Fields++
						hit[w.value] = true
						for _, i := range w.also {
							hit[i] = true
						}
					}
				}
			}
			// a container with nothing left to blank isnt named, the object always is, a mark that cant be used is worth a record whatever it blanked
			if fb.Fields == 0 && !w.object {
				continue
			}
		}
		// one fallback per container, its fields added up
		if i, ok := shown[path]; ok {
			out.Fallbacks[i].Fields += fb.Fields
			continue
		}
		shown[path] = len(out.Fallbacks)
		out.Fallbacks = append(out.Fallbacks, fb)
	}
	for i, h := range hit {
		if h {
			out.Hits = append(out.Hits, i)
		}
	}
	if out.Fields == 0 {
		return out, nil
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	// writing it the way pkg/snapshot writes every manifest, without HTML escaping and without the newline Encode adds
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return Found{}, err
	}
	r.ManifestJson = string(bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	// checking if the object records a hash, if so its recomputed the way pkg/snapshot.ObjectSHA256 does
	if r.GetSha256() != "" {
		sum := sha256.Sum256([]byte(r.GetManifestJson()))
		r.Sha256 = hex.EncodeToString(sum[:])
	}
	return out, nil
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

// isBlanked tells if v is a string blanked already
func isBlanked(v any) bool {
	s, ok := v.(string)
	return ok && blanked(s)
}

// drifts tells if a step can name another field once the manifest changes, an index or a stand-in
func drifts(k string) bool {
	return k[:2] == "i:" || ((k[:2] == "f:" || k[:2] == "n:") && standInShape.MatchString(k[2:]))
}

// anchorAt gives back the text that names item j of l apart from its position, empty when nothing does, and if what names it is blanked
// an item an n: step names is its name, a map item its first identity field, a string or number the item before it, or after it when its first
// a blanked anchor is weak, another value blanked it, so the item is taken only when its own value is the reported one or blanked too
func anchorAt(l []any, j int, kind string) (string, bool) {
	if m, ok := l[j].(map[string]any); ok {
		if kind == "n:" {
			if n, ok := m["name"].(string); ok {
				return "n:" + n, blanked(n)
			}
			return "", false
		}
		for _, f := range identityFields {
			if s, ok := m[f].(string); ok && s != "" {
				return "m:" + f + "=" + s, blanked(s)
			}
		}
		return "", false
	}
	if kind == "n:" {
		return "", false
	}
	switch {
	case j > 0:
		return "p:" + canonical(l[j-1]), isBlanked(l[j-1])
	case len(l) > 1:
		return "x:" + canonical(l[1]), isBlanked(l[1])
	}
	return "o:", false
}

// canonical writes a value as JSON, map keys sorted, so a neighbor reads the same on every side
func canonical(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

// sums holds the keyed hash of each string of one object, made once for every value about it and every round
type sums struct {
	// at are the strings' steps, and sum their hashes, in the same order
	at  [][]string
	sum []string
}

// wantSums gives back the value hashes of the marks of values, the ones the run scan looks for, a hash that isnt hex of its length left out, checkMark refuses its mark
func wantSums(values []agentprotocol.ReportedValue) map[[sha256.Size]byte]bool {
	want := map[[sha256.Size]byte]bool{}
	for _, v := range values {
		if v.Mark == nil || !hexSum.MatchString(v.Mark.Sum) {
			continue
		}
		var h [sha256.Size]byte
		if _, err := hex.Decode(h[:], []byte(v.Mark.Sum)); err == nil {
			want[h] = true
		}
	}
	return want
}

// newSums hashes every string under root that isnt blanked, nil without a key
// a value whose hash in want a string or a token matches is then known, and every other string that holds it between two signs is found by it too, whatever its parts or its place
// a value no string or token matches is looked for by scan, the spans of the strings' long runs, and is known once one of them matches
func newSums(root any, m *marker, want map[[sha256.Size]byte]bool) *sums {
	if m == nil {
		return nil
	}
	s := &sums{}
	type str struct {
		steps []string
		c     string
	}
	var strs []str
	// known is the value each hash of want matched, by its hex
	known := map[string]string{}
	keep := func(steps []string, h, t string) {
		s.at, s.sum = append(s.at, steps), append(s.sum, h)
		if _, ok := known[h]; !ok && wanted(want, h) {
			known[h] = t
		}
	}
	var walk func(v any, steps []string)
	walk = func(v any, steps []string) {
		switch c := v.(type) {
		case map[string]any:
			for _, k := range sortedKeys(c) {
				walk(c[k], append(slices.Clone(steps), "f:"+k))
			}
		case []any:
			for j, it := range c {
				walk(it, append(slices.Clone(steps), "i:"+strconv.Itoa(j)))
			}
		case string:
			if len(steps) > 0 && !blanked(c) {
				strs = append(strs, str{steps, c})
				keep(steps, m.sum(markValueDomain, c), c)
				// a value joined to its flag, inside a shell line or with a newline after it is a token of the string, so each token is hashed too and its string blanked whole
				// invoking tokens, its defined below
				for _, t := range tokens(c) {
					keep(steps, m.sum(markValueDomain, t), t)
				}
			}
		}
	}
	walk(root, nil)
	// the hashes no string or token matched, looked for in the strings' long runs
	missing := map[[sha256.Size]byte]bool{}
	for h := range want {
		if _, ok := known[hex.EncodeToString(h[:])]; !ok {
			missing[h] = true
		}
	}
	if len(missing) > 0 {
		for _, x := range strs {
			// invoking scan, its defined below
			for _, hit := range m.scan(x.c, missing) {
				keep(x.steps, hit.sum, hit.text)
			}
		}
	}
	// every string that holds a known value between two signs is found by its hash, a value shorter than minToken only whole, the way tokens finds it
	for _, h := range slices.Sorted(maps.Keys(known)) {
		v := known[h]
		if len(v) < minToken {
			continue
		}
		for _, x := range strs {
			if x.c != v && holdsValue(x.c, v) {
				s.at, s.sum = append(s.at, x.steps), append(s.sum, h)
			}
		}
	}
	return s
}

// wanted tells if the hex hash h is one of want
func wanted(want map[[sha256.Size]byte]bool, h string) bool {
	var b [sha256.Size]byte
	if len(want) == 0 || len(h) != hex.EncodedLen(sha256.Size) {
		return false
	}
	if _, err := hex.Decode(b[:], []byte(h)); err != nil {
		return false
	}
	return want[b]
}

// holdsValue tells if s holds v with a sign or the string's end on each side, the way signSep cuts, so a value inside a longer word, like shop inside shopping, isnt taken for it
func holdsValue(s, v string) bool {
	for i := 0; ; {
		j := strings.Index(s[i:], v)
		if j < 0 {
			return false
		}
		j += i
		before, after := true, true
		if j > 0 {
			r, _ := utf8.DecodeLastRuneInString(s[:j])
			before = signSep(r)
		}
		if k := j + len(v); k < len(s) {
			r, _ := utf8.DecodeRuneInString(s[k:])
			after = signSep(r)
		}
		// a value that starts or ends with a sign has its boundary there already
		if first, _ := utf8.DecodeRuneInString(v); signSep(first) {
			before = true
		}
		if last, _ := utf8.DecodeLastRuneInString(v); signSep(last) {
			after = true
		}
		if before && after {
			return true
		}
		_, n := utf8.DecodeRuneInString(s[j:])
		i = j + n
	}
}

// narrowSep, wideSep and signSep are where tokens splits a string, the narrow set = : @ / and whitespace, the wide one also quotes, ; & , ? brackets and backticks, the sign one every rune but a letter, a digit, - and _
// every split is run and every part kept, so a value that holds a sign of the wide set, like ; or ,, still matches whole as a part of the narrow split
func narrowSep(r rune) bool {
	return r == '=' || r == ':' || r == '@' || r == '/' || unicode.IsSpace(r)
}

func wideSep(r rune) bool { return narrowSep(r) || strings.ContainsRune(wideSigns, r) }

// signSep cuts at . | # $ + ! \ % and every other sign, so pre.V, V|base64, V#prod, V$X, V+x, !V!, \"V\" and V\n each give V
func signSep(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
}

const (
	wideSigns = "'\";&,?[]{}()<>`"
	// tokenTrim is what a part loses at each end, the quotes and brackets around a value
	tokenTrim = "'\"[]{}()<>`"
	// minToken is the shortest token hashed, so a short common word inside a string, like a hostname's shop, never matches a value; a string the value is whole is matched at any length
	minToken = 8
	// maxSpan is how many parts in a row a span joins, so a value that holds a sign a split cuts at, like base64's = padding, an AWS key's / or a password's : and @, is found inside a longer string
	maxSpan = 6
)

// part is one part of a split, its start and end in the string
type part struct{ start, end int }

// split gives back where the parts of s are, cut at every rune sep says
func split(s string, sep func(rune) bool) []part {
	var out []part
	start := -1
	for i, r := range s {
		if sep(r) {
			if start >= 0 {
				out = append(out, part{start, i})
				start = -1
			}
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, part{start, len(s)})
	}
	return out
}

// tokens gives back the parts of s a value can sit in, each once and minToken long or more, none when s is one part
// a part of each split, its quotes and brackets trimmed, so --password='V', ?password=V&sslmode, ;password=V;, V,other, PW=V;, [V], pre.V, V|base64 and !V! each give V
// a span of up to maxSpan parts in a row as the string holds them, signs between kept, and again with the = run after it, so V=, V== and a value holding : @ / or . is found too
// a part or span joined to a short flag gives what follows the flag too, -pV gives V, and a string that is JSON gives each of its string leaves and their parts, {"password":"V"} gives V
// a string with a percent escape gives its tokens unescaped too, so V%21 in a URL gives V!
// a run longer than maxSpan parts gives its edge spans too, so a value with any number of signs is found at the edge of a word, as in --key=V, KEY="V" or admin:V@db/shop
// a value with whitespace in it, inside a longer string, base64-encoded or split across two lines with a backslash is a known limit: its form changed, so no part of the string hashes to it, and the mark falls back to the floor its steps as written give
func tokens(s string) []string {
	var out []string
	keep := func(t string) {
		if len(t) >= minToken && t != s {
			out = append(out, t)
		}
	}
	// a part or span joined to a short flag, like -pV, gives what follows the flag too, one sign of flag or two
	add := func(t string) {
		keep(t)
		if len(t) > 2 && t[0] == '-' && t[1] != '-' {
			keep(t[2:])
			if len(t) > 3 {
				keep(t[3:])
			}
		}
	}
	for k, sep := range []func(rune) bool{narrowSep, wideSep, signSep} {
		parts := split(s, sep)
		for i, pt := range parts {
			p := s[pt.start:pt.end]
			add(p)
			t := strings.Trim(p, tokenTrim)
			add(t)
			// the spans that start at this part, each as the string holds it and with the = run after it
			for j := i; j < len(parts) && j < i+maxSpan; j++ {
				// a span never crosses whitespace, hashing every run of words of every config file costs six times the tokens, so a value with a space in it is found whole or as a JSON leaf
				if j > i && strings.IndexFunc(s[parts[j-1].end:parts[j].start], unicode.IsSpace) >= 0 {
					break
				}
				end := parts[j].end
				if j > i {
					sp := s[pt.start:end]
					add(sp)
					add(strings.Trim(sp, tokenTrim))
				}
				eq := end
				for eq < len(s) && s[eq] == '=' {
					eq++
				}
				if eq > end {
					sp := s[pt.start:eq]
					add(sp)
					add(strings.TrimLeft(sp, tokenTrim))
				}
			}
		}
		// invoking edgeSpans for the runs too long for a span to cover, its defined below
		for _, sp := range edgeSpans(s, parts, k == 1) {
			add(sp)
			add(strings.Trim(sp, tokenTrim))
		}
	}
	// invoking url.PathUnescape for a string with a percent escape, + kept as it is so base64 stays whole
	if strings.Contains(s, "%") {
		if u, err := url.PathUnescape(s); err == nil && u != s {
			add(u)
			out = append(out, tokens(u)...)
		}
	}
	// invoking jsonLeaves for the strings of a JSON string, its defined below
	for _, leaf := range jsonLeaves(s) {
		if leaf != s {
			out = append(out, leaf)
		}
		for _, t := range tokens(leaf) {
			add(t)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// edgeParts is how many parts from each end of a run an edge span starts or ends at, so --key=V, KEY="V", Bearer V and admin:V@db/shop each give V
const edgeParts = 4

// edgeSpans gives back the spans of each run of parts longer than maxSpan that start at one of its first edgeParts parts and end at one of its last edgeParts, each also with the = run after it
// a run is parts with no whitespace between, or for the wide split, wide true, no whitespace or wide sign, so a value with any number of / = : @ in it, like a one-line base64 key, is found at any length
// a run of n bytes gives at most 2*edgeParts*edgeParts spans of up to n bytes each, so the bytes hashed grow linearly with the string, never with its parts squared
// a shorter run needs none, its spans of up to maxSpan parts already join every pair of its parts
// a span that holds a double quote is hashed like any other, a value can hold one, like concatenated or quoted list strings
func edgeSpans(s string, parts []part, wide bool) []string {
	var out []string
	for i := 0; i < len(parts); {
		// invoking runEnd, its defined below
		j := runEnd(s, parts, i, wide)
		// parts i to j-1 are one run
		if j-i > maxSpan {
			for a := i; a < i+edgeParts; a++ {
				for b := j - edgeParts; b < j; b++ {
					end := parts[b].end
					out = append(out, s[parts[a].start:end])
					eq := end
					for eq < len(s) && s[eq] == '=' {
						eq++
					}
					if eq > end {
						out = append(out, s[parts[a].start:eq])
					}
				}
			}
		}
		i = j
	}
	return out
}

// runEnd gives back the end of the run of parts that starts at part i, the first part after it a gap breaks from, len(parts) when none does
// a gap breaks a run when it holds whitespace, or for the wide split, wide true, a wide sign
func runEnd(s string, parts []part, i int, wide bool) int {
	j := i + 1
	for j < len(parts) && strings.IndexFunc(s[parts[j-1].end:parts[j].start], func(r rune) bool { return unicode.IsSpace(r) || (wide && strings.ContainsRune(wideSigns, r)) }) < 0 {
		j++
	}
	return j
}

const (
	// midParts is how many parts in a row the run scan joins, so a value of up to midParts parts is found anywhere in a run, its start, middle or end, not only within maxSpan parts or at a run's edges
	midParts = 40
	// maxTrim is how many quotes and brackets the run scan trims from each end of a span, one at a time, so a value's own edge quote inside a wrapper, '"V' or ["V"], is found and not only V
	maxTrim = 3
)

// scanHit is a span scan found, its hash, hex, and its text
type scanHit struct{ sum, text string }

// scan gives back each hash in want that a span of s hashes to, and the span, each once, for the spans tokens doesnt give
// a span is up to midParts parts in a row of one run, of the narrow or the wide split, with 0 to maxTrim quotes and brackets trimmed from each end and again with the = run after it
// each start hashes its parts as it goes and ends a hash at each part, so a run of n bytes costs at most midParts*n bytes hashed and a few ends per part per start, linear in the string, never its parts squared
// a span is only ended when it is one tokens doesnt hash, more than maxSpan parts or trimmed another way, and never shorter than minToken
// a string with a percent escape is scanned unescaped too, and a JSON string with an escape its leaves, the way tokens reads them
// a value of more than midParts parts inside a run, away from its edges, is a known limit, edgeSpans finds it at a run's edges only
func (m *marker) scan(s string, want map[[sha256.Size]byte]bool) []scanHit {
	var out []scanHit
	seen := map[[sha256.Size]byte]bool{}
	var buf [sha256.Size]byte
	domain := []byte(markValueDomain)
	// end ends the hash written so far, and keeps it when its one of want
	// st and pos are where the hash being written starts and how far its written
	var st, pos int
	end := func() {
		m.scanEnds++
		h := [sha256.Size]byte(m.h.Sum(buf[:0]))
		if want[h] && !seen[h] {
			seen[h] = true
			out = append(out, scanHit{sum: hex.EncodeToString(h[:]), text: s[st:pos]})
		}
	}
	trimmed := func(r byte) bool { return strings.IndexByte(tokenTrim, r) >= 0 }
	// raw is s as bytes, made once so a write never copies
	raw := []byte(s)
	for k, sep := range []func(rune) bool{narrowSep, wideSep} {
		parts := split(s, sep)
		// lead and trail are how many quotes and brackets each part starts and ends with
		lead, trail := make([]int, len(parts)), make([]int, len(parts))
		for i, pt := range parts {
			for lead[i] < pt.end-pt.start && trimmed(s[pt.start+lead[i]]) {
				lead[i]++
			}
			for trail[i] < pt.end-pt.start && trimmed(s[pt.end-1-trail[i]]) {
				trail[i]++
			}
		}
		for i := 0; i < len(parts); {
			// invoking runEnd, its defined above
			j := runEnd(s, parts, i, k == 1)
			for a := i; a < j; a++ {
				last := min(j, a+midParts)
				// a span of the wide split inside its run starts and ends at a sign of the narrow split, so the narrow scan hashed it, only spans at the run's first part or to its last are new
				edgeOnly := k == 1 && a > i
				if edgeOnly && last < j {
					continue
				}
				// checking if a span from a can need the scan, more than maxSpan parts or a quote or bracket to trim another way than tokens does, if not a starts no hash
				maxTrail := 0
				for b := a; b < min(last, a+maxSpan); b++ {
					maxTrail = max(maxTrail, trail[b])
				}
				if last-a <= maxSpan && lead[a] < 2 && maxTrail < 2 && (lead[a] == 0 || maxTrail == 0) {
					continue
				}
				if edgeOnly {
					maxTrail = trail[j-1]
				}
				for ds := 0; ds <= min(lead[a], maxTrim); ds++ {
					st = parts[a].start + ds
					m.h.Reset()
					m.h.Write(domain)
					pos = st
					write := func(e int) {
						m.h.Write(raw[pos:e])
						m.scanBytes += e - pos
						pos = e
					}
					for b := a; b < last; b++ {
						long := b-a+1 > maxSpan
						pe := parts[b].end
						// a span of the wide split that isnt at its run's edge is hashed as it goes and not ended
						if edgeOnly && b < j-1 {
							write(pe)
							continue
						}
						// the ends of part b, the most trimmed first, so the hash only ever grows
						for d := min(trail[b], maxTrim); d >= 0; d-- {
							e := pe - d
							if e < pos || e-st < minToken {
								continue
							}
							write(e)
							// a span tokens hashes already, as written or trimmed whole, isnt ended again
							if !long && ((ds == 0 && d == 0) || (ds == lead[a] && d == trail[b])) {
								continue
							}
							end()
						}
						eq := pe
						for eq < len(s) && s[eq] == '=' {
							eq++
						}
						if eq > pe && eq-st >= minToken && pe >= pos {
							write(eq)
							if long || (ds != 0 && ds != lead[a]) {
								end()
							}
						}
					}
				}
			}
			i = j
		}
	}
	// a string with a percent escape, and a JSON string's leaves, the way tokens reads them
	if strings.Contains(s, "%") {
		if u, err := url.PathUnescape(s); err == nil && u != s {
			out = append(out, m.scan(u, want)...)
		}
	}
	// a JSON string with no escape holds each leaf as written, so only one with a backslash has leaves to scan
	if strings.Contains(s, `\`) {
		for _, leaf := range jsonLeaves(s) {
			out = append(out, m.scan(leaf, want)...)
		}
	}
	return out
}

// jsonLeaves gives back the string leaves of s when it is a JSON object or list, none when it isnt
func jsonLeaves(s string) []string {
	t := strings.TrimSpace(s)
	if len(t) < 2 || (t[0] != '{' && t[0] != '[') {
		return nil
	}
	var v any
	if json.Unmarshal([]byte(t), &v) != nil {
		return nil
	}
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch c := v.(type) {
		case map[string]any:
			for _, k := range sortedKeys(c) {
				walk(c[k])
			}
		case []any:
			for _, x := range c {
				walk(x)
			}
		case string:
			out = append(out, c)
		}
	}
	walk(v)
	return out
}

// find gives back the steps of every string whose hash is want
func (s *sums) find(want string) [][]string {
	if s == nil || want == "" {
		return nil
	}
	var out [][]string
	for i, h := range s.sum {
		if hmac.Equal([]byte(h), []byte(want)) {
			out = append(out, s.at[i])
		}
	}
	return out
}

// the tests a check runs on the value reached
const (
	// checkString passes a string, for a value with no mark followed as written
	checkString = iota
	// checkValue passes the reported value or a blanked string, for a drifting step with nothing beside it to name it
	checkValue
	// checkWeak is checkValue for an item taken by a blanked anchor, failing it drops the item and nothing else
	checkWeak
)

// check is a test the value reached has to pass, set at a drifting step that couldnt be sure of its item
type check struct {
	kind int
	// steps are the container blanked whole when the test fails, rest the reported steps after it
	steps, rest []string
	// origin is the weak step the item came from
	origin int
}

// at is one value reached, the concrete steps that reach it and the checks it has to pass
type at struct {
	v      any
	steps  []string
	checks []check
}

// whole is a container to blank the strings of, at steps, the reported steps after it rest, and why
// object is the whole object, every string but its identity fields and label maps, and also the fields named
type whole struct {
	steps, rest []string
	reason      string
	object      bool
	fields      [][]string
	// record is a path to name with nothing to blank, a verified empty mark whose value was found as written
	record string
}

// located is what locate found for one value, the fields to blank and the containers to blank whole once nothing else blanks
type located struct {
	fields [][]string
	whole  []whole
}

// locate gives back the concrete steps of every field of root the reported value means, sorted, each once, and the containers it couldnt find it in
func locate(root any, v agentprotocol.ReportedValue, m *marker, ss *sums) located {
	var out located
	mark := v.Mark
	// checking if the value is marked, if so the mark is checked first, one that cant be used blanks every field the steps could name and then the object, fail closed
	if mark != nil {
		// invoking checkMark, its defined above
		why := checkMark(mark, v.Keys, m)
		// checking if its an empty mark made under the key, if so it holds nothing to find the value by and its followed as with no mark, the reason kept
		if why == FallbackMarkEmpty {
			plain := v
			plain.Mark = nil
			out := locate(root, plain, m, ss)
			for i := range out.whole {
				out.whole[i].reason = FallbackMarkEmpty
			}
			// a value its steps still reach is blanked there, and named once so the empty mark is on record, nothing named when its steps reach nothing
			if len(out.whole) == 0 && len(out.fields) > 0 {
				out.whole = []whole{{reason: FallbackMarkEmpty, record: SafePath(v.Path)}}
			}
			return out
		}
		if why != "" {
			return unusable(root, v.Keys, why)
		}
	}
	var anchors []string
	if mark != nil && len(mark.Anchors) == len(v.Keys) {
		anchors = mark.Anchors
	}
	var bySum [][]string
	if mark != nil {
		bySum = ss.find(mark.Sum)
	}
	// gone is a drifting step whose anchor isnt there, its container blanked unless the value has a hash that found nothing, the value removed
	gone := func(steps, rest []string) {
		if mark.Sum != "" && len(bySum) == 0 {
			return
		}
		out.whole = append(out.whole, whole{steps: steps, rest: rest, reason: FallbackAnchorGone})
	}
	// weak are the containers items came from by a blanked anchor, weakFound if one of them was the value
	var weak []whole
	var weakFound []bool
	front := []at{{v: root}}
	// going down the steps, a drifting step followed by its anchor
	for i, k := range v.Keys {
		var next []at
		for _, f := range front {
			// checking if the step can drift, if not its followed as written
			if !drifts(k) {
				if x, ok := child(f.v, k); ok {
					next = append(next, at{v: x, steps: append(slices.Clone(f.steps), k), checks: f.checks})
				}
				continue
			}
			// checking if the value is marked, if not its followed as written and has to reach a string
			if mark == nil {
				x, ok := child(f.v, k)
				if !ok {
					out.whole = append(out.whole, whole{steps: f.steps, rest: v.Keys[i+1:], reason: FallbackUnmarked})
					continue
				}
				next = append(next, at{v: x, steps: append(slices.Clone(f.steps), concrete(f.v, k)),
					checks: append(slices.Clone(f.checks), check{kind: checkString, steps: f.steps, rest: v.Keys[i+1:]})})
				continue
			}
			// checking if the step has an anchor, if so every item whose anchor matches is one
			if anchors != nil && anchors[i] != "" {
				// invoking anchoredItems, its defined below
				strong, loose := anchoredItems(f.v, k, anchors[i], m)
				for _, c := range strong {
					next = append(next, at{v: c.v, steps: append(slices.Clone(f.steps), c.steps...), checks: f.checks})
				}
				if len(strong) > 0 {
					continue
				}
				if len(loose) == 0 {
					gone(f.steps, v.Keys[i+1:])
					continue
				}
				// the items beside a blanked anchor, each taken only when its value is the reported one or blanked
				o := len(weak)
				weak, weakFound = append(weak, whole{steps: f.steps, rest: v.Keys[i+1:]}), append(weakFound, false)
				for _, c := range loose {
					next = append(next, at{v: c.v, steps: append(slices.Clone(f.steps), c.steps...),
						checks: append(slices.Clone(f.checks), check{kind: checkWeak, origin: o})})
				}
				continue
			}
			x, ok := child(f.v, k)
			// checking if theres a value hash to check the field by, if not, or the step reaches nothing, the container is blanked
			if mark.Sum == "" || !ok {
				out.whole = append(out.whole, whole{steps: f.steps, rest: v.Keys[i+1:], reason: FallbackValueChanged})
				continue
			}
			next = append(next, at{v: x, steps: append(slices.Clone(f.steps), concrete(f.v, k)),
				checks: append(slices.Clone(f.checks), check{kind: checkValue, steps: f.steps, rest: v.Keys[i+1:]})})
		}
		front = next
	}
	for _, f := range front {
		s, isString := f.v.(string)
		isValue := isString && (blanked(s) || (mark != nil && m.match(markValueDomain, s, mark.Sum)))
		// invoking failed for the first check the value fails, outermost first, its defined below
		c, bad := failed(f.checks, isString, isValue)
		if bad {
			switch c.kind {
			case checkString:
				out.whole = append(out.whole, whole{steps: c.steps, rest: c.rest, reason: FallbackUnmarked})
			case checkValue:
				out.whole = append(out.whole, whole{steps: c.steps, rest: c.rest, reason: FallbackValueChanged})
			}
			// a weak item that isnt the value is dropped, and its step decides below
			continue
		}
		for _, c := range f.checks {
			if c.kind == checkWeak {
				weakFound[c.origin] = true
			}
		}
		out.fields = append(out.fields, f.steps)
	}
	// a weak step none of whose items was the value is an anchor gone
	for o, w := range weak {
		if !weakFound[o] {
			gone(w.steps, w.rest)
		}
	}
	// a string found by its hash alone is never an identity field, a label map's or a selector's, blanking one breaks the object, the floor below still blanks one the steps reach as written
	for _, steps := range bySum {
		if !identityAt(root, steps) {
			out.fields = append(out.fields, steps)
		}
	}
	// what the value with no mark blanks is always blanked too, a mark is never less safe than none: its steps as written are the floor, as BlankReported blanks them
	// so a neighbor of a found value is kept only where the steps as written dont reach it, the secure floor wins over keeping it
	if mark != nil {
		// checking if the mark found no field, if so its form changed or it was removed, and the floor's containers give that reason
		reason := ""
		if len(out.fields) == 0 {
			reason = FallbackMarkNotFound
		}
		plain := v
		plain.Mark = nil
		// invoking locate with no mark, the steps followed as written
		none := locate(root, plain, m, ss)
		out.fields = append(out.fields, none.fields...)
		for _, w := range none.whole {
			if reason != "" {
				w.reason = reason
			}
			out.whole = append(out.whole, w)
		}
	}
	// sorting and keeping each field once, so every side blanks the same fields in the same order
	slices.SortFunc(out.fields, func(a, b []string) int { return slices.Compare(a, b) })
	out.fields = slices.CompactFunc(out.fields, slices.Equal)
	return out
}

// unusable gives back what locate finds for a value whose mark cant be used, fail closed, never less than it finds with no mark
// every string the steps could name, a step that cant drift as written and a drifting one as every item it could stand for, so a label map, which the object's fallback keeps, still loses the value
// then the whole object, every string but its identity fields and label maps, with reason why, the hash that would have found the value where it moved cant be used
func unusable(root any, keys []string, why string) located {
	w := whole{reason: why, object: true}
	front := []at{{v: root}}
	for _, k := range keys {
		var next []at
		for _, f := range front {
			// invoking candidates for the items the step could name, its defined below
			for _, c := range candidates(f.v, k) {
				if x, ok := child(f.v, c); ok {
					next = append(next, at{v: x, steps: append(slices.Clone(f.steps), c)})
				}
			}
		}
		front = next
	}
	for _, f := range front {
		if s, ok := f.v.(string); ok && len(f.steps) > 0 && !blanked(s) {
			w.fields = append(w.fields, f.steps)
		}
	}
	return located{whole: []whole{w}}
}

// candidates gives back the concrete steps from v that step k could name: k as written, and for a drifting step every item it could stand for, an index every item, a stand-in every secret-looking key or item name
func candidates(v any, k string) []string {
	var out []string
	if _, ok := child(v, k); ok {
		out = append(out, concrete(v, k))
	}
	if !drifts(k) {
		return out
	}
	switch c := v.(type) {
	case map[string]any:
		if k[:2] == "f:" {
			// invoking SiblingLabels for the keys a stand-in can stand for, its defined in label.go
			for name := range SiblingLabels(sortedKeys(c)) {
				out = append(out, "f:"+name)
			}
		}
	case []any:
		switch k[:2] {
		case "i:":
			for j := range c {
				out = append(out, "i:"+strconv.Itoa(j))
			}
		case "n:":
			for name := range SiblingLabels(itemNames(c)) {
				out = append(out, "n:"+name)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// objectStrings adds to fields every string of root that isnt blanked already, but its identity fields and label maps
func objectStrings(root any, fields *[][]string) {
	m, ok := root.(map[string]any)
	if !ok {
		leaves(root, nil, fields)
		return
	}
	for _, k := range sortedKeys(m) {
		step := "f:" + k
		if objectIdentity[step] || labelMap(step, m[k]) {
			continue
		}
		// checking if its the metadata, if so its name and the fields like it are kept
		if md, ok := m[k].(map[string]any); ok && k == "metadata" {
			for _, mk := range sortedKeys(md) {
				s := "f:" + mk
				if metadataIdentity[s] || labelMap(s, md[mk]) {
					continue
				}
				leaves(md[mk], []string{step, s}, fields)
			}
			continue
		}
		leaves(m[k], []string{step}, fields)
	}
}

// failed gives back the first of checks the value reached fails, and if one does
func failed(checks []check, isString, isValue bool) (check, bool) {
	for _, c := range checks {
		if (c.kind == checkString && !isString) || (c.kind != checkString && !isValue) {
			return c, true
		}
	}
	return check{}, false
}

// anchoredItems gives back each item of v whose anchor for step k hashes to want, with its concrete step, and each item beside a blanked anchor
func anchoredItems(v any, k, want string, m *marker) (strong, loose []at) {
	switch c := v.(type) {
	case map[string]any:
		if k[:2] != "f:" {
			return nil, nil
		}
		for _, key := range sortedKeys(c) {
			if m.match(markAnchorDomain, "f:"+key, want) {
				strong = append(strong, at{v: c[key], steps: []string{"f:" + key}})
			}
		}
	case []any:
		for j, it := range c {
			a, weak := anchorAt(c, j, k[:2])
			if a == "" {
				continue
			}
			step := "i:" + strconv.Itoa(j)
			if k[:2] == "n:" {
				step = "n:" + a[2:]
			}
			// a blanked anchor reads the same beside every blanked item, so it only ever names an item loosely, whatever its hash
			switch {
			case weak:
				loose = append(loose, at{v: it, steps: []string{step}})
			case m.match(markAnchorDomain, a, want):
				strong = append(strong, at{v: it, steps: []string{step}})
			}
		}
	}
	return strong, loose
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

// expand adds to fields the strings of container c, at steps, the reported steps rest reach from any of its items, each drifting step in rest taken as every item
// a string where rest goes on is a field too, a number or a bool never is, and a label map is left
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
	case string:
		leaves(c, steps, fields)
	}
}

// follow goes down rest from v, at steps, and adds the strings reached
func follow(v any, steps, rest []string, fields *[][]string) {
	if labelMap(steps[len(steps)-1], v) {
		return
	}
	switch v.(type) {
	case map[string]any, []any:
	default:
		// a string is a field, whatever steps were left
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

// leaves adds to fields every string at or under v, at steps, that isnt blanked already, outside label maps
func leaves(v any, steps []string, fields *[][]string) {
	switch c := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(c) {
			if labelMap("f:"+k, c[k]) {
				continue
			}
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
