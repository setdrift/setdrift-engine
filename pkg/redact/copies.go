// finds what an annotation holds under its encodings, so a copy of an object kept by an apply tool is judged as the object it is
// kubectl, kapp and wrangler (Rancher and k3s) each keep the object they applied in an annotation, plain JSON or base64 of gzip of it, and a copy can hold every value the object had
// the rule goes by what the value decodes to, never by the annotation's name, so a tool that does the same under another name is handled alike
// an annotation whose value is a copy of an object is dropped like last-applied, one holding other JSON, YAML or encoded text is judged by names and patterns once decoded
// one object's annotations share one budget of what may be decoded, so a small value cant be made to decode for ever, and what the budget leaves undecoded is never kept

package redact

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/klauspost/compress/zstd"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// maxLayers is the most encodings taken off one value, counting the strings inside it, so a value cant be made to decode for ever
// wrangler's copy is two, base64 then gzip, a deeper one is still judged up to this
const maxLayers = 8

const (
	// maxDecodeBytes is the most one object's annotations may decode, parse and inflate, over every annotation and every string in them
	// the gatekeeper inflates up to twice this for one manifest, so what the collector judged and kept never runs past the gatekeeper's limit
	maxDecodeBytes = 4 << 20
	// maxDecodes is the most encodings one object's annotations may try to take off
	maxDecodes = 1 << 16
)

// notJudged is why a value is replaced when the budget ran out before all of it was decoded, what was left could hold anything
const notJudged = "too much encoded text to judge"

// secretCopyWhy is why a copy of a Secret is redacted
const secretCopyWhy = "a copy of a Secret"

// budget is what one object may still decode, shared by all of its annotations and every string in them
// refused counts the times it said no, a value that got a no while it was judged holds something nobody looked at
// strict reads only YAML that parses, for a field's text rather than an annotation's
// preview says the object is one that goes into the snapshot, whose values are read once as the gatekeeper inflates them, previewInflate in preview.go, a copy found inside it isnt
// ranOut is set once the budget said no for want of bytes, rather than for a stream cut short
type budget struct {
	bytes, decodes, refused int
	strict, preview, ranOut bool
}

// newBudget gives back a full budget, for one object
func newBudget() *budget { return &budget{bytes: maxDecodeBytes, decodes: maxDecodes} }

// take takes n bytes from the budget, and says no when there arent that many left
func (b *budget) take(n int) bool {
	if n > b.bytes {
		b.bytes = 0
		b.refused++
		b.ranOut = true
		return false
	}
	b.bytes -= n
	return true
}

// peeled is what peel got to: the JSON or YAML a value holds, the text it got to, how many encodings it took off and whether the document came from YAML
type peeled struct {
	doc    any
	text   string
	took   int
	ok     bool
	isYAML bool
}

// peel takes a value and gives back the JSON or YAML it holds under up to layers encodings, base64, base32 or hex, compressed or not, and JSON text of a string
// it gives back the text it got to and how many encodings it took off, and ok false when that text isnt JSON or YAML of an object or a list
// every byte it decodes, parses or inflates is taken from b, and it stops where b says no
func peel(s string, layers int, b *budget) peeled {
	// going through the encodings, one each time round, until the text is JSON or YAML or doesnt decode
	for took := 0; ; took++ {
		t := strings.TrimSpace(s)
		// checking if its JSON text of an object, a list or a string, if so its parsed
		if len(t) >= 2 && (t[0] == '{' || t[0] == '[' || t[0] == '"') {
			if !b.take(len(t)) {
				return peeled{text: s, took: took}
			}
			var v any
			if json.Unmarshal([]byte(t), &v) == nil {
				// checking if its JSON of a string, if so thats one more encoding to take off
				inner, isString := v.(string)
				if !isString {
					return peeled{doc: v, text: s, took: took, ok: true}
				}
				if took >= layers {
					return peeled{text: s, took: took}
				}
				s = inner
				continue
			}
		}
		// invoking yamlDoc and checking if its YAML of an object, its defined below
		if doc, ok := yamlDoc(t, b); ok {
			return peeled{doc: doc, text: s, took: took, ok: true, isYAML: true}
		}
		// checking if theres no encoding left to take off
		if took >= layers {
			return peeled{text: s, took: took}
		}
		// invoking decodeOne to take off one encoding, its defined below
		next, decoded := decodeOne(t, b)
		if !decoded {
			return peeled{text: s, took: took}
		}
		s = next
	}
}

var (
	// yamlKey matches a line of YAML that starts an object a tool keeps or a Secret holds, at the start of the line or of a list item
	yamlKey = regexp.MustCompile(`(?m)^(?:- )?(?:apiVersion|kind|data|stringData|items):`)
	// yamlDocEnd splits YAML into its documents
	yamlDocEnd = regexp.MustCompile(`(?m)^---[ \t]*(?:#.*)?$`)
	// secretLine matches a YAML line naming a Secret as its kind, at any indentation and in a list item, it reads YAML that doesnt parse
	// its every line the gatekeeper takes for a Secret's kind, and more
	secretLine = regexp.MustCompile(`(?m)^[ \t]*(?:- )?kind:[ \t]*["']?Secret["']?[ \t]*(?:#.*)?$`)
)

// yamlDoc takes text and, when its YAML with a line that starts an object a tool keeps, gives back each document of it that is an object or a list, taking what it parses from b
// one document comes back as it is, more than one as a list
// a document that doesnt parse but names a Secret on a line of its own comes back as a Secret, so a copy of one that only nearly parses isnt kept, unless b is strict
// the gatekeeper reads YAML line by line rather than parsing it, so the two differ on flow style, tabs, quoted keys, anchors, tags and block scalars, known and left as they are, see yamlSecret in internal/gatekeeper/contract/budget.go
func yamlDoc(t string, b *budget) (any, bool) {
	// checking if it has a line that starts an object, otherwise its not parsed
	if !yamlKey.MatchString(t) {
		return nil, false
	}
	if !b.take(len(t)) {
		return nil, false
	}
	var docs []any
	// going through each document
	for _, part := range yamlDocEnd.Split(t, -1) {
		j, err := yaml.YAMLToJSON([]byte(part))
		var v any
		// checking if it parses, if not, its a copy of a Secret when a line names one
		if err != nil || json.Unmarshal(j, &v) != nil {
			if !b.strict && secretLine.MatchString(part) {
				docs = append(docs, map[string]any{"kind": "Secret"})
			}
			continue
		}
		// checking if its an object or a list, a document of a scalar is text
		switch v.(type) {
		case map[string]any, []any:
			docs = append(docs, v)
		}
	}
	switch len(docs) {
	case 0:
		return nil, false
	case 1:
		return docs[0], true
	}
	return docs, true
}

// decodeOne takes text and gives back the text it holds under one encoding, base64 (wrapped or spaced), base32 or hex, compressed with gzip, zlib, zstd or deflate or not
// it gives back false when its none of those, or doesnt decode to readable text, or the budget ran out
func decodeOne(t string, b *budget) (string, bool) {
	// taking out the spaces and line breaks base64 can be wrapped or spaced at, as the gatekeeper reads it
	w := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, t)
	// checking if its too short to be worth decoding, or not a single word of the characters encodings use
	if len(w) < minDecoded || !tokenShape.MatchString(w) {
		return "", false
	}
	// checking if theres a decoding and the bytes for it left
	if b.decodes <= 0 {
		b.refused++
		return "", false
	}
	b.decodes--
	if !b.take(len(w)) {
		return "", false
	}
	// trying each encoding in turn, the first that decodes to text wins, decoders are defined in decode.go
	for _, d := range decoders {
		raw, ok := d.decode(w)
		// checking if it didnt decode
		if !ok {
			continue
		}
		// invoking unpack to inflate it when its compressed, its defined below
		if out, ok := unpack(raw, b); ok {
			raw = out
		}
		// checking if it decoded to readable text, invoking printable, its defined in patterns.go
		if len(raw) >= 8 && printable(string(raw)) {
			return string(raw), true
		}
	}
	return "", false
}

// minCut is the least a stream with a weak start, zlib's header or raw deflate with none, must inflate to before its cut counts, as random bytes start either often
// a cut stream counts only when its input ran out, what came out reads as text and its bytes are varied, so random bytes, which almost always fail on a bad code first, dont
// and neither do the bytes under a run of one letter or a few, like XXXX or abab, which can read as deflate that runs on to their end
// the gatekeeper's rule is the same
const minCut = 16

// varied tells if bytes are as varied as compressed ones are, at least half of them, up to 256 of them, different, the bytes under a run of a few letters repeat
func varied(b []byte) bool {
	var seen [256]bool
	n := 0
	for _, c := range b {
		if !seen[c] {
			seen[c] = true
			n++
		}
	}
	return 2*n >= min(len(b), 256)
}

// unpack takes bytes and, when theyre compressed, gzip, zlib, zstd or raw deflate, gives them back inflated, taking what it inflates from b
// gzip and zstd are told by their magic numbers, once one matched any error from the decoder means the stream couldnt be inflated in full, and b counts it as refused
// zlib's two-byte header random bytes can have, and raw deflate has none, so its tried only on bytes that arent text, and either counts as cut by minCut's rule, and raw deflate is kept only when it ends cleanly
// a stream that would inflate past what b has left, or is cut short, gives false, and b counts it as refused
// the gatekeeper's unpack has the same rules
func unpack(raw []byte, b *budget) ([]byte, bool) {
	var r io.Reader
	// strong is a stream told by its magic number, deflate is raw deflate with no header
	strong, deflate := false, false
	// checking how it starts
	switch {
	case len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b:
		g, err := gzip.NewReader(bytes.NewReader(raw))
		// checking if the rest of its header is gzip's, if not its other bytes that start the same
		if err != nil {
			return nil, false
		}
		r, strong = g, true
	case len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd:
		z, err := zstd.NewReader(bytes.NewReader(raw), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max(b.bytes, 1))))
		// checking if the decoder refused it already, if so it couldnt be inflated
		if err != nil {
			b.refused++
			return nil, false
		}
		defer z.Close()
		r, strong = z, true
	case len(raw) >= 2 && raw[0]&0x0f == 8 && (uint16(raw[0])<<8|uint16(raw[1]))%31 == 0:
		z, err := zlib.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, false
		}
		r = z
	case len(raw) >= 2 && !printable(string(raw)):
		r, deflate = flate.NewReader(bytes.NewReader(raw)), true
	default:
		return nil, false
	}
	// reading one byte past what the budget has, so a stream that runs past it is told from one that ends at it
	out, err := io.ReadAll(io.LimitReader(r, int64(b.bytes)+1))
	if len(out) > b.bytes {
		b.take(len(out))
		return nil, false
	}
	// checking if the stream was cut short or the decoder refused it, if so what came out is only its first part, and the budget refuses the value rather than pass that on
	// gzip and zstd always count, a weak stream only when its input ran out after minCut bytes of text and its bytes are varied, invoking readable and varied, theyre defined below
	if err != nil {
		if strong || (errors.Is(err, io.ErrUnexpectedEOF) && len(out) >= minCut && readable(out) && varied(raw)) {
			b.refused++
		}
		return nil, false
	}
	// checking if raw deflate ended cleanly in nothing, if so its taken for bytes that arent compressed
	if deflate && len(out) == 0 {
		return nil, false
	}
	b.take(len(out))
	return out, true
}

// readable tells if b is text, valid UTF-8 with no control character but a tab or line break, as the gatekeeper's readable does
// its printable in patterns.go but for a U+FFFD written out, which printable takes for a rune that didnt decode, so a cut stream counts here whenever it does there
func readable(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, r := range string(b) {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	return true
}

// headed tells if bytes start like gzip, zstd or zlib, a stream unpack knows by how it starts rather than raw deflate, which has no header
func headed(raw []byte) bool {
	return (len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b) ||
		(len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd) ||
		(len(raw) >= 2 && raw[0]&0x0f == 8 && (uint16(raw[0])<<8|uint16(raw[1]))%31 == 0)
}

// objectCopy tells if decoded JSON is a Kubernetes object, a map naming its apiVersion and kind, or a Secret in any form, invoking secretShaped, its defined below
func objectCopy(v any) bool {
	m, ok := v.(map[string]any)
	if !ok {
		return false
	}
	av, _ := m["apiVersion"].(string)
	kind, _ := m["kind"].(string)
	return (av != "" && kind != "") || secretShaped(m)
}

// secretShaped tells if a map is a Secret: its kind is Secret, whatever its apiVersion, or it names no kind and holds stringData, or data beside a type, as only a Secret does
// a map with the Secret kind and a name beside it and no values is a reference to one, like a HelmRelease's valuesFrom, not a copy
// the gatekeeper's rule is the same, a copy it would find is one the collector drops
func secretShaped(m map[string]any) bool {
	kind, hasKind := m["kind"]
	_, stringData := m["stringData"].(map[string]any)
	_, data := m["data"].(map[string]any)
	// checking if its kind is Secret, if so its a Secret unless its a reference to one, which names it beside its kind and holds no values
	if kind == "Secret" {
		_, named := m["name"]
		return !named || data || stringData
	}
	if hasKind {
		return false
	}
	_, typed := m["type"].(string)
	return stringData || (data && typed)
}

// holdsSecretCopy tells if decoded JSON or YAML is a copy of a Secret, or a list of objects or a List one of whose items is
func holdsSecretCopy(v any) bool {
	switch n := v.(type) {
	case map[string]any:
		if secretShaped(n) {
			return true
		}
		items, _ := n["items"].([]any)
		return slices.ContainsFunc(items, holdsSecretCopy)
	case []any:
		return slices.ContainsFunc(n, holdsSecretCopy)
	}
	return false
}

// dropCopies takes an object and drops each annotation whose value is a copy of an object, plain or encoded, as last-applied is dropped, taking what it decodes from b
// a copy can hold every value the object had, and on a Secret all of them, so its never kept, a Secret's records the removal as a redaction
// YAML is a copy only when it holds a Secret's, other YAML is ordinary text a person wrote, its judged by redactAnnotations
// an annotation the budget ran out on is dropped too, as what was left of it could be a copy
func dropCopies(o *resource.Object, isSecret bool, b *budget) {
	ann := o.GetAnnotations()
	// checking if theres any annotation
	if len(ann) == 0 {
		return
	}
	dropped := false
	// going through the annotations in sorted order, so the redactions come out the same every run
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		refused := b.refused
		// invoking peel, objectCopy and holdsSecretCopy and checking if the value is a copy of an object, theyre defined above
		p := peel(ann[k], maxLayers, b)
		isCopy := p.ok && ((!p.isYAML && objectCopy(p.doc)) || holdsSecretCopy(p.doc))
		if !isCopy && b.refused == refused {
			continue
		}
		delete(ann, k)
		dropped = true
		// checking if its a Secret, if so the removal is recorded as last-applied's is
		if isSecret {
			o.Redactions = append(o.Redactions, &snapshotv1alpha1.Redaction{
				Path:   "metadata.annotations." + k,
				Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_LAST_APPLIED_CONFIGURATION,
			})
		}
	}
	// checking if any was dropped, if so the annotations are set again
	if dropped {
		o.SetAnnotations(ann)
	}
}

// decodedSecret takes a value, how many more encodings can be taken off and the object's budget, and gives back what takes its place when it holds a secret once decoded, why, and true
// JSON or YAML it holds is judged by names and patterns (decodedDoc below), and a copy of an object inside it is redacted as that object
// JSON that wasnt encoded is given back without the secret, anything encoded, YAML or holding a copy of a Secret is given back as Placeholder, as it cant be told where the secret is in it
// text that isnt JSON or YAML is judged once decoded, by the patterns and assignments decodedWhyIn uses
// a value the budget ran out on is given back as Placeholder, what wasnt decoded could hold anything
func decodedSecret(s string, layers int, b *budget) (out, why string, ok bool) {
	refused := b.refused
	// invoking decodedIn to judge it, its defined below
	out, why, ok, _ = decodedIn(s, layers, b)
	// checking if the budget said no while it was judged, if so its replaced whole
	if b.refused > refused {
		return Placeholder, notJudged, true
	}
	return out, why, ok
}

// decodedIn is decodedSecret without the check of the budget, it also tells if the value held a copy of a Secret
func decodedIn(s string, layers int, b *budget) (out, why string, ok, secretCopy bool) {
	// invoking peel to take off the encodings, its defined above
	p := peel(s, layers, b)
	// checking if it holds JSON or YAML
	if p.ok {
		// invoking decodedDoc to judge it, its defined below
		doc, why, whole := decodedDoc(p.doc, layers-p.took, b)
		if why == "" {
			return s, "", false, false
		}
		// checking if it was encoded, YAML or holds a copy of a Secret, if so its replaced whole
		if p.took > 0 || p.isYAML || whole {
			return Placeholder, why + " in an encoded value", true, whole
		}
		out, err := json.Marshal(doc)
		if err != nil {
			return Placeholder, why, true, false
		}
		return string(out), why, true, false
	}
	// checking if it was encoded, if so the text its of is judged, invoking decodedWhyIn, its defined in decode.go
	if p.took > 0 {
		if why := decodedWhyIn(nil, p.text, "an encoded value"); why != "" {
			return Placeholder, why, true, false
		}
	}
	return s, "", false, false
}

// decodedDoc takes JSON an annotation held, how many more encodings can be taken off and the object's budget, and gives it back with its secret values replaced, why the first was one, and true when it held a copy of a Secret
// a copy of a Secret in it, or a List holding one, is replaced whole, as the gatekeeper refuses one in any form, a copy of another object is redacted as that object
// a value under a secret-like name or that matches a credential pattern is replaced
// a string that holds more JSON or encoded text is judged the same way, and a value with no name to go on is judged by patterns only
// an annotation is configuration a tool wrote, a random-looking ID in it is usual, so its not judged by how random it looks
func decodedDoc(v any, layers int, b *budget) (any, string, bool) {
	why := ""
	whole := false
	// note keeps the first reason found
	note := func(w string) {
		if why == "" {
			why = w
		}
	}
	var each func(v any) any
	each = func(v any) any {
		switch n := v.(type) {
		case map[string]any:
			// invoking holdsSecretCopy and checking if its a copy of a Secret or a List holding one, its defined above
			if holdsSecretCopy(n) {
				note(secretCopyWhy)
				whole = true
				return Placeholder
			}
			// checking if its a copy of an object, if so its redacted as one, invoking redactCopy, its defined below
			if objectCopy(n) {
				out, w, secret := redactCopy(n, layers, b)
				if w != "" {
					note(w)
				}
				whole = whole || secret
				return out
			}
			// checking if its a name/value pair, like an env var, if so the name judges the value, invoking namedSecret, its defined in names.go
			if name, ok := n["name"].(string); ok {
				if val, ok := n["value"].(string); ok && val != Placeholder && namedSecret(name, val) {
					n["value"] = Placeholder
					note("secret-like name " + Label(name))
				}
			}
			// going through the keys in sorted order, a string under a secret-like key is replaced, anything else is judged further
			for _, k := range slices.Sorted(maps.Keys(n)) {
				if s, ok := n[k].(string); ok && s != Placeholder && namedSecret(k, s) {
					n[k] = Placeholder
					note("secret-like key " + Label(k))
					continue
				}
				n[k] = each(n[k])
			}
		case []any:
			for i := range n {
				n[i] = each(n[i])
			}
		case string:
			// invoking matchValue to check the credential patterns, its defined in patterns.go
			if w := matchValue(n); w != "" {
				note(w)
				return scrub(n)
			}
			// checking if theres an encoding left to take off, if so the string is judged decoded, invoking decodedIn, its defined above
			if layers > 0 {
				if out, w, ok, secret := decodedIn(n, layers-1, b); ok {
					note(w)
					whole = whole || secret
					return out
				}
			}
		}
		return v
	}
	return each(v), why, whole
}

// redactCopy takes a copy of an object found inside an annotation, how many more encodings can be taken off and the object's budget, and redacts it as the object it is
// it gives back the copy, why, empty when nothing in it was a secret, and true when its annotations held a copy of a Secret
// the copy's own annotations are judged with what is left of the encodings and the budget, not afresh, so copies held inside copies end
func redactCopy(m map[string]any, layers int, b *budget) (map[string]any, string, bool) {
	meta, _ := m["metadata"].(map[string]any)
	var held any
	// checking if it has annotations, if so theyre held out of the redaction and judged below
	if meta != nil {
		held = meta["annotations"]
		delete(meta, "annotations")
	}
	o := resource.New(&unstructured.Unstructured{Object: m})
	// invoking redactObjectIn to redact it with what is left of the budget, its defined in redact.go
	redactObjectIn(o, b)
	why := ""
	// checking if anything in it was redacted
	if len(o.Redactions) > 0 {
		why = "a secret value in a copy of " + o.GetKind()
	}
	secret := false
	// checking if it had annotations, if so theyre judged as decoded JSON is, invoking decodedDoc, its defined above
	if held != nil {
		out, w, inner := decodedDoc(held, layers, b)
		if why == "" {
			why = w
		}
		secret = inner
		if meta, ok := o.Object["metadata"].(map[string]any); ok {
			meta["annotations"] = out
		}
	}
	return o.Object, why, secret
}

// secretCopyText tells if a field's string is plain JSON or YAML of a Secret, or of a list or List holding one, like a ConfigMap key holding a Secret's manifest under any name
// its parsed only when it names a Secret or stringData, and never decoded, so it costs no more than its own length
func secretCopyText(s string) bool {
	// checking if it could be one, without parsing
	if !strings.Contains(s, "Secret") && !strings.Contains(s, "stringData") {
		return false
	}
	// invoking peel with no encodings to take off, and holdsSecretCopy, theyre defined above
	p := peel(s, 0, &budget{bytes: 2*len(s) + 1, strict: true})
	return p.ok && holdsSecretCopy(p.doc)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
