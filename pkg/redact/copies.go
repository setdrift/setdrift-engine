// finds what an annotation holds under its encodings, so a copy of an object kept by an apply tool is judged as the object it is
// kubectl, kapp and wrangler (Rancher and k3s) each keep the object they applied in an annotation, plain JSON or base64 of gzip of it, and a copy can hold every value the object had
// the rule goes by what the value decodes to, never by the annotation's name, so a tool that does the same under another name is handled alike
// an annotation whose value is a copy of an object is dropped like last-applied, one holding other JSON, YAML or encoded text is judged by names and patterns once decoded
// one object's annotations share one budget of what may be decoded, so a small value cant be made to decode for ever, and what the budget leaves undecoded is never kept

package redact

import (
	"bytes"
	"compress/bzip2"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"setdrift.io/setdrift-engine/internal/workcount"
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
	// sealed is set once a layer was xz, which isnt read, and counts as refused, what is under it wasnt looked at
	sealed bool
	// read keeps what each gzipped word inflated to, for a Reading, so each look at one object inflates a word once, nil for every other budget, see reading.go
	read *wordReads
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
	yamlKey = workcount.MustCompile(`(?m)^(?:- )?(?:apiVersion|kind|data|stringData|items):`)
	// yamlDocEnd splits YAML into its documents
	yamlDocEnd = workcount.MustCompile(`(?m)^---[ \t]*(?:#.*)?$`)
	// secretLine matches a YAML line naming a Secret as its kind, at any indentation and in a list item, it reads YAML that doesnt parse
	// its every line the gatekeeper takes for a Secret's kind, and more
	secretLine = workcount.MustCompile(`(?m)^[ \t]*(?:- )?kind:[ \t]*["']?Secret["']?[ \t]*(?:#.*)?$`)
)

// yamlDoc takes text and, when its YAML with a line that starts an object a tool keeps, gives back each document of it that is an object or a list, taking what it parses from b
// one document comes back as it is, more than one as a list
// a document that doesnt parse but names a Secret on a line of its own comes back as a Secret, so a copy of one that only nearly parses isnt kept, unless b is strict
// the gatekeeper reads YAML line by line rather than parsing it, so the two differ on flow style, tabs, quoted keys, anchors, tags and block scalars, known and left as they are, see yamlSecret in internal/gatekeeper/contract/budget.go
func yamlDoc(t string, b *budget) (any, bool) {
	workcount.Add(len(t))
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
	// taking out the spaces and line breaks base64 can be wrapped or spaced at, and line breaks and slashes written as JSON escapes, as the gatekeeper reads it
	t = jsonWrapped.Replace(t)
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

// unpack takes bytes and, when theyre compressed, gzip, bzip2, zlib, zstd or raw deflate, gives them back inflated, taking what it inflates from b
// gzip, bzip2 and zstd are told by their magic numbers and zlib by its header, raw deflate has none, so its tried on any bytes that arent text
// xz, told by its magic number, isnt read, b counts it as refused and sealed, so the value is replaced as encoded too deep, brotli has no magic number and reads as any other bytes
// a stream that ends early or holds a bad code gives back what came out before it did, which is judged like the rest, text or not, nothing past that point can be read
// false means nothing came out, or the stream would inflate past what b has left, which b counts as refused
// the gatekeeper's unpack has the same rules
func unpack(raw []byte, b *budget) ([]byte, bool) {
	// invoking stream, its defined below
	s := stream(raw, b)
	return s.out, len(s.out) > 0
}

// inflated is what stream got from some bytes: what came out, whether they started like gzip or zstd, and whether the stream ended cleanly at their end
type inflated struct {
	out           []byte
	strong, whole bool
	// follows tells that a gzip member, zstd frame or bzip2 stream ended and the bytes after it arent another, which the decoder never reads
	follows bool
}

// stream is unpack, telling too how the bytes started and whether the stream ended cleanly at their end, a stream that did is compressed beyond doubt
func stream(raw []byte, b *budget) inflated {
	var r io.Reader
	in := bytes.NewReader(raw)
	var s inflated
	var members *gzipMembers
	// checking how it starts
	switch {
	case len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b:
		g, err := gzip.NewReader(in)
		// checking if the rest of its header is gzip's, if not its other bytes that start the same
		if err != nil {
			return s
		}
		// read a member at a time, invoking gzipMembers, its defined below
		g.Multistream(false)
		members = &gzipMembers{g: g, in: in}
		r, s.strong = members, true
	case bzip2Start(raw):
		r, s.strong = bzip2.NewReader(in), true
	case len(raw) >= 6 && string(raw[:6]) == "\xfd7zXZ\x00":
		b.refused++
		b.sealed = true
		return s
	case len(raw) >= 4 && raw[0] == 0x28 && raw[1] == 0xb5 && raw[2] == 0x2f && raw[3] == 0xfd:
		s.strong = true
		z, err := zstd.NewReader(in, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(max(b.bytes, 1))))
		// checking if the decoder refused it already for its size, if so it couldnt be inflated, invoking overflow, its defined below
		if err != nil {
			if overflow(err) {
				b.take(b.bytes + 1)
			}
			return s
		}
		defer z.Close()
		r = z
	case len(raw) >= 2 && raw[0]&0x0f == 8 && (uint16(raw[0])<<8|uint16(raw[1]))%31 == 0:
		z, err := zlib.NewReader(in)
		if err != nil {
			return s
		}
		r = z
	case len(raw) >= 2 && !printable(string(raw)):
		r = flate.NewReader(in)
	default:
		return s
	}
	// reading one byte past what the budget has, so a stream that runs past it is told from one that ends at it
	out, err := io.ReadAll(io.LimitReader(r, int64(b.bytes)+1))
	// counting what came out, for the tests that bound how work grows, invoking workcount.Add, it does nothing unless a test counts
	workcount.Add(len(out))
	// checking if it ran past what is left, or zstd said it would, if so the budget refuses it
	if len(out) > b.bytes || (err != nil && overflow(err)) {
		b.take(b.bytes + 1)
		return inflated{strong: s.strong}
	}
	b.take(len(out))
	s.out, s.whole = out, err == nil && in.Len() == 0
	s.follows = s.strong && (memberEnded(err) || members != nil && members.follows)
	// checking if bzip2 that failed ended a stream first, invoking bzip2Ended, its defined below
	if s.strong && err != nil && !s.follows && bzip2Start(raw) {
		s.follows = bzip2Ended(raw, len(out))
	}
	return s
}

// bzip2Ended tells if bzip2 bytes hold a whole stream before a later one's start, BZh and a block size, so what fails after it follows a stream that ended
// the decoder reads the streams one after another without saying where one ended, so the bytes before each of the first 3 later starts are decoded alone, each at most limit bytes, what came out of all of them
func bzip2Ended(b []byte, limit int) bool {
	tries := 0
	for i := 4; tries < 3 && i < len(b); {
		j := bytes.Index(b[i:], []byte("BZh"))
		if j < 0 {
			return false
		}
		k := i + j
		if k+3 < len(b) && '1' <= b[k+3] && b[k+3] <= '9' {
			tries++
			n, err := io.Copy(io.Discard, io.LimitReader(bzip2.NewReader(bytes.NewReader(b[:k])), int64(limit)+1))
			if err == nil && n <= int64(limit) {
				return true
			}
		}
		i = k + 1
	}
	return false
}

// gzipMembers reads gzip one member at a time, so the bytes after a member that ended are told apart from a member cut short
// follows is set when bytes after an ended member end early, dont start another member or dont decode, none of which the check reads past
type gzipMembers struct {
	g              *gzip.Reader
	in             *bytes.Reader
	ended, follows bool
}

// Read gives what the members inflate to, one after another, going on to the next member when one ends and bytes are left
func (m *gzipMembers) Read(p []byte) (int, error) {
	for {
		n, err := m.g.Read(p)
		if err == io.EOF {
			m.ended = true
			if m.in.Len() == 0 {
				return n, io.EOF
			}
			// checking if the bytes after it start another member, if not they follow it unread
			if rerr := m.g.Reset(m.in); rerr != nil {
				m.follows = true
				return n, rerr
			}
			m.g.Multistream(false)
			if n > 0 {
				return n, nil
			}
			continue
		}
		// a member after one that ended that doesnt decode follows it unread too
		if err != nil && m.ended {
			m.follows = true
		}
		return n, err
	}
}

// memberEnded tells if a strong decoder's error says a gzip member, zstd frame or bzip2 stream ended whole and what follows it doesnt start another
// the first one's start was checked before decoding, so a bad start can only be a later one's
func memberEnded(err error) bool {
	var bz bzip2.StructuralError
	return errors.Is(err, gzip.ErrHeader) || errors.Is(err, zstd.ErrMagicMismatch) || errors.As(err, &bz) && string(bz) == "bad magic value in continuation file"
}

// textCutShort tells if what a strong stream cut short gave is text, as readable does, but for a rune split by the cut at its end and a stray control byte or bad rune, up to one byte in 16
// a stream cut short holds what came out before the cut, so its last rune can be split, and a byte put among text mustnt hide the text from the check
func textCutShort(b []byte) bool {
	// taking off a rune the cut split at the end
	for k := 1; k <= 3 && k <= len(b); k++ {
		if utf8.RuneStart(b[len(b)-k]) {
			if !utf8.FullRune(b[len(b)-k:]) {
				b = b[:len(b)-k]
			}
			break
		}
	}
	if len(b) < 8 {
		return false
	}
	bad := 0
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && n == 1 || unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			bad += n
		}
		i += n
	}
	return bad*16 <= len(b)
}

// bzip2Start tells if bytes start like bzip2, its magic number, a block size from 1 to 9, then the magic of its first block or of the stream's end, as the gatekeeper's bzip2Start does
func bzip2Start(b []byte) bool {
	return len(b) >= 10 && string(b[:3]) == "BZh" && '1' <= b[3] && b[3] <= '9' &&
		(string(b[4:10]) == "\x31\x41\x59\x26\x53\x59" || string(b[4:10]) == "\x17\x72\x45\x38\x50\x90")
}

// overflow tells if a decoder's error is zstd saying the stream needs more memory or would inflate past its limit
func overflow(err error) bool {
	return errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) || errors.Is(err, zstd.ErrFrameSizeExceeded)
}

// readable tells if b is text, valid UTF-8 with no control character but a tab or line break, as the gatekeeper's readable does
// its printable in patterns.go but for a U+FFFD written out, which printable takes for a rune that didnt decode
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
