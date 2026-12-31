// Package redactor is the one redactor of what an e2e run keeps on disk, a capture, a log or a CLI's output, built on SetDrift's own pkg/redact,
// so no secret value is ever kept, whatever shape it comes in
// a YAML or JSON document has each Kubernetes object redacted as an export redacts it, by redact.Object, and any other document by redact.Values,
// then every string left in it is judged again as text, so a value inside a multi-line block under a neutral key goes too
// text is judged by every word, not by key names: redact.Message, redact.Scrub and private-key blocks first, then each word as a value,
// by redact.Values, and each base64 word decoded and judged the same way, then the account of each cloud id is taken out
// every file is judged again by a raw pass, each line as text, so a secret the parsed view doesnt see, in a comment, after a document's end
// or under a duplicate key, never stays, and each value a rule takes out, and each the raw pass finds outside the parsed view, is seen by the run,
// see Run, and hidden wherever else it is
// what cant be parsed or judged is never kept as it was, Bytes fails and the caller keeps Unjudged in its place
//
//	Text(s string) string                        any text, every line and word judged
//	Value(v any) any                             a decoded YAML or JSON document, changed in place where it can be
//	Bytes(name string, in []byte) ([]byte, error) a whole file, its kind picked by its name's extension and its content
//	(*Run).Redact(name, in)                      Bytes for one file of a run, the run's known values and every value seen before taken out too
//	Stand(err error) []byte                      what stands in for a file Bytes failed on, Unjudged and the reason
//	File(path string, dry bool) (Result, error)  a file redacted in place, Unjudged in its place when it cant be judged
//	Serve(sock, root, run, lifeline) error       the run's one redactor, see serve.go, and Send a request to it
package redactor

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// Placeholder is what each secret value is replaced with, pkg/redact's own
const Placeholder = redact.Placeholder

// Unjudged is the start of what stands in for a file that couldnt be parsed or judged, the reason follows it, never a word of the file
const Unjudged = Placeholder + ": this file couldnt be judged, so none of it is kept"

// ErrUnjudged is the error Bytes gives for what it cant parse or judge, wrapped with the reason
var ErrUnjudged = errors.New(unjudgedWords)

// unjudgedWords are ErrUnjudged's words, which Stand takes off the reason
const unjudgedWords = "couldnt be judged"

// Stand gives what stands in for a file Bytes failed on, Unjudged and the reason, naming no word of the file
func Stand(err error) []byte {
	return []byte(Unjudged + ", " + strings.TrimPrefix(redact.Scrub(err), unjudgedWords+": ") + "\n")
}

// Text takes any text and gives it back with each secret value in it replaced by Placeholder, judging every line and every word
func Text(s string) string {
	return text(s, 2, true, nil)
}

// rawText is Text without reading a line as a JSON document, every word of every line judged as it stands, comments and markers too,
// the raw pass Bytes checks its parsed pass by
func rawText(s string) string {
	return text(s, 2, false, nil)
}

// text is Text, depth says how many times a base64 word is decoded and judged again, docs if a line that holds a JSON document is judged as one,
// and found, when it isnt nil, is given each secret it takes out, as it stood
func text(s string, depth int, docs bool, found func(string)) string {
	if found == nil {
		found = func(string) {}
	}
	s = privateKeys(s, found)
	before := s
	s = redact.Message(s)
	s = redact.Scrub(errors.New(s))
	if s != before {
		for _, l := range strings.Split(before, "\n") {
			scrubbed(l, found)
		}
	}
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		// a line that ends in a backslash goes on in the next, so the lines are judged joined too, a value split across them is one value
		j := i
		for j < len(lines)-1 && continues(lines[j]) {
			j++
		}
		if j > i {
			joined := strings.TrimSuffix(strings.TrimRight(lines[i], "\r"), `\`)
			for k := i + 1; k <= j; k++ {
				next := strings.TrimLeft(timestamp.ReplaceAllString(lines[k], ""), " \t")
				if k < j {
					next = strings.TrimSuffix(strings.TrimRight(next, "\r"), `\`)
				}
				joined += next
			}
			if jl := line(joined, depth, docs, found); jl != joined {
				out = append(out, jl)
				i = j + 1
				continue
			}
		}
		for k := i; k <= j; k++ {
			out = append(out, line(lines[k], depth, docs, found))
		}
		i = j + 1
	}
	return accounts(strings.Join(out, "\n"))
}

// continues tells if a line ends in a backslash that escapes its newline, not in an escaped backslash
func continues(l string) bool {
	l = strings.TrimRight(l, "\r")
	n := len(l) - len(strings.TrimRight(l, `\`))
	return n%2 == 1
}

// scrubbed gives found each value pkg/redact's message and error scrubs take out of a line, never the keys around it: at each place their copy
// writes a placeholder, the first word past any word that is a key, followed by a colon or an equals sign, unless the line held a placeholder there
func scrubbed(l string, found func(string)) {
	for n := 0; n < 16 && l != ""; n++ {
		r := redact.Scrub(errors.New(redact.Message(l)))
		if r == l {
			return
		}
		i := 0
		for i < len(l) && i < len(r) && l[i] == r[i] {
			i++
		}
		// the copy and the line may share the placeholder's first letters, so the value starts where the placeholder does
		from := max(i-len(Placeholder), 0)
		if k := strings.Index(r[from:], Placeholder); k >= 0 && from+k <= i {
			i = from + k
		}
		if strings.HasPrefix(l[i:], Placeholder) {
			l = l[i+len(Placeholder):]
			continue
		}
		rest := l[i:]
		ms := word.FindAllStringIndex(rest, 4)
		if len(ms) == 0 {
			return
		}
		next := len(rest)
		for k, m := range ms {
			after := strings.TrimLeft(rest[m[1]:], `"'`+"` ")
			if k < 3 && (strings.HasPrefix(after, ":") || strings.HasPrefix(after, "=")) {
				continue
			}
			found(rest[m[0]:m[1]])
			next = m[1]
			break
		}
		l = rest[next:]
	}
}

// privateKeyBlock matches a PEM private key, its body across lines or with its newlines escaped, and an opening with no end, to the text's end
var privateKeyBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----.*?(-----END [A-Z0-9 ]*PRIVATE KEY( BLOCK)?-----|\z)`)

// privateKeys replaces each private key block whole, giving found the block and each line of its body
func privateKeys(s string, found func(string)) string {
	return privateKeyBlock.ReplaceAllStringFunc(s, func(b string) string {
		found(b)
		for _, l := range strings.Split(b, "\n") {
			found(strings.TrimSpace(l))
		}
		return Placeholder
	})
}

// line judges one line, a JSON document on it as a document when docs is true, and every word of the rest
func line(l string, depth int, docs bool, found func(string)) string {
	t := strings.TrimSpace(l)
	if docs && (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) {
		var doc any
		if json.Unmarshal([]byte(t), &doc) == nil {
			if b, err := marshal(Value(doc)); err == nil {
				return l[:strings.Index(l, t[:1])] + string(b)
			}
			return Placeholder
		}
	}
	// a word a stray backslash splits, one that escapes nothing, is judged with its backslashes taken out, so neither half is kept,
	// a word with an escape in it, like \n, is judged as its parts, as the text it stands for would be
	l = wide.ReplaceAllStringFunc(l, func(w string) string {
		if !strings.Contains(w, `\`) || escape.MatchString(w) {
			return w
		}
		if j := strings.ReplaceAll(w, `\`, ""); len(j) >= 8 && secretWord(j, depth) {
			found(w)
			found(j)
			return Placeholder
		}
		return w
	})
	return word.ReplaceAllStringFunc(l, func(w string) string {
		if secretWord(w, depth) {
			found(w)
			return Placeholder
		}
		// a word made of parts, like a URL or key:value, has each part judged too
		return part.ReplaceAllStringFunc(w, func(p string) string {
			if len(p) >= 8 && secretWord(p, depth) {
				found(p)
				return Placeholder
			}
			return p
		})
	})
}

// wide is a word of a line with its backslashes in it
var wide = regexp.MustCompile("[^\\s\"'`,;()\\[\\]{}<>=|]+")

// escape is a backslash escape, like \n or \t, which parts a word as its newline or tab would
var escape = regexp.MustCompile(`\\[nrtbfu0"/\\]`)

// word is a word of a line, what lies between spaces, quotes and punctuation that parts a key from its value
var word = regexp.MustCompile("[^\\s\"'`,;()\\[\\]{}<>=|\\\\]+")

// part is a part of a word, between the colons, slashes and at signs of a URL or a key:value
var part = regexp.MustCompile(`[^:/@]+`)

// base64Shape is a word that can be base64, standard or URL-safe, padded or not
var base64Shape = regexp.MustCompile(`^[A-Za-z0-9+/_-]{16,}={0,2}$`)

// secretWord tells if a word is a secret value by itself, as pkg/redact judges a field's value, or decodes from base64 to text that holds one
func secretWord(w string, depth int) bool {
	if w == "" || strings.Contains(w, Placeholder) || placeholder64(w) {
		return false
	}
	if v, _ := redact.Values(w); v != any(w) {
		return true
	}
	if depth <= 0 || !base64Shape.MatchString(w) {
		return false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		b, err := enc.DecodeString(w)
		if err != nil || !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			continue
		}
		if d := string(b); text(d, depth-1, true, nil) != d {
			return true
		}
	}
	return false
}

// placeholder64 tells if a word is Placeholder in base64, what pkg/redact puts in a Secret's data, which is no secret
func placeholder64(w string) bool {
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
		if b, err := enc.DecodeString(w); err == nil && string(b) == Placeholder {
			return true
		}
	}
	return false
}

// the cloud ids whose account is taken out, an Azure id's subscription and an ARN's account number
var (
	azureSub   = regexp.MustCompile(`(?i)/subscriptions/[^/\s'"]+`)
	arnAccount = regexp.MustCompile(`\b(arn:aws[a-z-]*:[a-z0-9-]*:[a-z0-9-]*:)\d{12}:`)
)

// accounts takes the account out of each cloud id, which is personal data, not a secret, but is never kept either
func accounts(s string) string {
	s = azureSub.ReplaceAllString(s, "/subscriptions/<subscription>")
	return arnAccount.ReplaceAllString(s, "${1}<account>:")
}

// Value takes a decoded YAML or JSON document and gives it back redacted, a Kubernetes object or a list of them as an export redacts it,
// anything else by its values, then every string left in it judged as text
// a value taken out in one place is taken out wherever else it is, a password's value under a neutral key too
func Value(v any) any {
	return value(v, nil)
}

// value is Value, found, when it isnt nil, given each value taken out
func value(v any, found func(string)) any {
	orig := deepCopy(v)
	r := leaves(structured(v), found)
	if found != nil {
		replaced(orig, r, found)
	}
	gone := map[string]bool{}
	removed(orig, r, gone)
	if len(gone) == 0 {
		return r
	}
	return everywhere(r, gone)
}

// replaced gives found each string of a document that its redacted copy replaced whole by Placeholder, at the same place, a value a rule took out,
// never a key or a name of a part replaced whole, so what the run sees as secret is only what a rule judged one
func replaced(a, b any, found func(string)) {
	switch x := a.(type) {
	case string:
		if y, ok := b.(string); ok && y == Placeholder && x != y {
			found(x)
		}
	case map[string]any:
		if y, ok := b.(map[string]any); ok {
			for k, v := range x {
				if bv, has := y[k]; has {
					replaced(v, bv, found)
				}
			}
		}
	case []any:
		if y, ok := b.([]any); ok {
			for i, v := range x {
				if i < len(y) {
					replaced(v, y[i], found)
				}
			}
		}
	}
}

// deepCopy copies a decoded document
func deepCopy(v any) any {
	switch n := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(n))
		for k, x := range n {
			m[k] = deepCopy(x)
		}
		return m
	case []any:
		a := make([]any, len(n))
		for i, x := range n {
			a[i] = deepCopy(x)
		}
		return a
	}
	return v
}

// removed adds to gone each string of a document that its redacted copy took out, a value or a key, and every string of a part it replaced whole
func removed(a, b any, gone map[string]bool) {
	add := func(s string) {
		if len(s) >= 4 && !strings.Contains(s, Placeholder) {
			gone[s] = true
		}
	}
	switch x := a.(type) {
	case string:
		if y, ok := b.(string); !ok || x != y {
			add(x)
		}
	case map[string]any:
		y, ok := b.(map[string]any)
		for k, v := range x {
			if bv, has := y[k]; ok && has {
				removed(v, bv, gone)
				continue
			}
			if ok {
				add(k)
			}
			strs(v, add)
		}
	case []any:
		y, ok := b.([]any)
		for i, v := range x {
			if ok && i < len(y) {
				removed(v, y[i], gone)
			} else {
				strs(v, add)
			}
		}
	}
}

// strs gives add each string value of a document, 8 characters or more, a part replaced whole may hold words too
func strs(v any, add func(string)) {
	switch n := v.(type) {
	case string:
		if len(n) >= 8 {
			add(n)
		}
	case map[string]any:
		for _, x := range n {
			strs(x, add)
		}
	case []any:
		for _, x := range n {
			strs(x, add)
		}
	}
}

// everywhere replaces each string of a document that is one of gone, and each part of a string that is one of 8 characters or more
func everywhere(v any, gone map[string]bool) any {
	str := func(s string) string {
		if gone[s] {
			return Placeholder
		}
		for g := range gone {
			if len(g) >= 8 && strings.Contains(s, g) {
				s = strings.ReplaceAll(s, g, Placeholder)
			}
		}
		return s
	}
	switch n := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(n))
		for k := range n {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			x := everywhere(n[k], gone)
			if nk := str(k); nk != k {
				delete(n, k)
				for i := 2; ; i++ {
					if _, taken := n[nk]; !taken {
						break
					}
					nk = fmt.Sprintf("%s-%d", Placeholder, i)
				}
				n[nk] = x
				continue
			}
			n[k] = x
		}
	case []any:
		for i, x := range n {
			n[i] = everywhere(x, gone)
		}
	case string:
		return str(n)
	}
	return v
}

// structured redacts a document by pkg/redact's object and value entry points
func structured(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		r, _ := redact.Values(v)
		return r
	}
	if items, ok := m["items"].([]any); ok {
		for i, it := range items {
			items[i] = structured(it)
		}
		rest := map[string]any{}
		for k, x := range m {
			if k != "items" {
				rest[k] = x
			}
		}
		r, _ := redact.Values(rest)
		if rm, ok := r.(map[string]any); ok {
			rm["items"] = items
			return rm
		}
		return m
	}
	if _, kind := m["kind"].(string); kind {
		if _, api := m["apiVersion"].(string); api {
			o := resource.New(&unstructured.Unstructured{Object: m})
			redact.Object(o)
			return o.Object
		}
	}
	r, _ := redact.Values(m)
	return r
}

// leaves judges every string in a document as text, its keys too, a key that holds a secret is replaced by Placeholder, numbered when two do
func leaves(v any, found func(string)) any {
	switch n := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(n))
		for k := range n {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			x := leaves(n[k], found)
			if text(k, 2, true, found) == k {
				n[k] = x
				continue
			}
			delete(n, k)
			nk := Placeholder
			for i := 2; ; i++ {
				if _, taken := n[nk]; !taken {
					break
				}
				nk = fmt.Sprintf("%s-%d", Placeholder, i)
			}
			n[nk] = x
		}
	case []any:
		for i, x := range n {
			n[i] = leaves(x, found)
		}
	case string:
		return text(n, 2, true, found)
	}
	return v
}

// marshal writes a document as compact JSON, with no HTML escapes
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// Bytes takes a whole file and its name and gives it back redacted, a YAML or JSON document as documents, JSON lines line by line and anything else as text
// it fails with ErrUnjudged when the file isnt text, or its name or content says YAML or JSON and it doesnt parse, and the caller keeps Unjudged in its place
func Bytes(name string, in []byte) ([]byte, error) {
	return NewRun().Redact(name, in)
}

// ansi is a terminal's escape sequence, a color or a cursor move, taken out of every file before it is judged
var ansi = regexp.MustCompile(`\x1b(\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(\x07|\x1b\\)|[@-Z\\-_])`)

// Redact is Bytes for one file of the run: the run's known values and every value it saw taken out before are hidden first,
// then a raw pass judges every line of the file as text, its comments, what follows a document's end and every duplicate key too,
// and the parsed pass judges it as documents, each value either takes out is seen by the run, and the copy is written with every one hidden,
// so a value a rule takes out in one place, a YAML document, a JSON line or a line of text, is hidden in every other place of the file too
// a copy the raw pass still finds a secret in is judged as text once more, and fails as unjudged if that still holds one
func (r *Run) Redact(name string, in []byte) ([]byte, error) {
	in = ansi.ReplaceAll(in, nil)
	if !isText(in) {
		return nil, fmt.Errorf("%w: it isnt text", ErrUnjudged)
	}
	// the run's known values and those it saw before are hidden first, where they stand in the raw file, split across lines too
	if h := r.Hide(string(in)); h != string(in) {
		in = []byte(h)
		if _, err := judge(name, in, false, nil); err != nil {
			// hiding one broke the document's shape, a value that stood unquoted, so the file is kept as text, every line judged
			name = "hidden.txt"
		}
	}
	out, err := judge(name, in, true, r.See)
	if err != nil {
		return nil, err
	}
	// a secret the raw pass finds that the parsed view doesnt hold, in a comment, after a document's end, under an earlier duplicate key,
	// is seen too, so the hiding below takes it out wherever else it is
	ts := unseen(name, in)
	for _, t := range ts {
		r.See(t)
	}
	out = []byte(r.Hide(string(out)))
	if clean(string(out), ts) {
		return out, nil
	}
	if raw := r.Hide(rawText(string(in))); clean(raw, ts) {
		return []byte(raw), nil
	}
	return nil, fmt.Errorf("%w: its raw text holds a secret its redacted copy kept", ErrUnjudged)
}

// unseen gives each secret the raw pass finds in a file that its parsed view doesnt hold, in a comment, after a document's end,
// under an earlier duplicate key, so no rule of the parsed pass ever judged it
// one the parsed view holds was judged there, by its key and place, which the raw pass cant see
func unseen(name string, in []byte) []string {
	var ts []string
	text(string(in), 2, false, func(t string) {
		if len(t) >= 4 && !strings.Contains(t, Placeholder) {
			ts = append(ts, t)
		}
	})
	if len(ts) == 0 {
		return nil
	}
	norm, err := judge(name, in, false, nil)
	if err != nil {
		return ts
	}
	var out []string
	for _, t := range ts {
		if !holds(string(norm), t) {
			out = append(out, t)
		}
	}
	return out
}

// holds tells if s holds t, as is, JSON-escaped, or joined across a backslash's line break
func holds(s, t string) bool {
	q, _ := json.Marshal(t)
	return strings.Contains(s, t) || strings.Contains(s, strings.Trim(string(q), `"`)) || strings.Contains(lineBreak.ReplaceAllString(s, ""), t)
}

// clean tells if s holds none of ts
func clean(s string, ts []string) bool {
	for _, t := range ts {
		if holds(s, t) {
			return false
		}
	}
	return true
}

// lineBreak is a backslash that escapes a line break and the indent after it
var lineBreak = regexp.MustCompile(`\\\r?\n[ \t]*`)

// judge is Bytes, without redacting when redacting is false, so File can tell a change of format from a value taken out
func judge(name string, in []byte, redacting bool, found func(string)) ([]byte, error) {
	if !isText(in) {
		return nil, fmt.Errorf("%w: it isnt text", ErrUnjudged)
	}
	doc := func(v any) any {
		if redacting {
			return value(v, found)
		}
		return v
	}
	ext := strings.ToLower(filepath.Ext(name))
	t := bytes.TrimSpace(in)
	if len(t) == 0 {
		return in, nil
	}
	// a JSON document, as kubectl get -o json gives
	if t[0] == '{' || t[0] == '[' {
		var v any
		if json.Unmarshal(t, &v) == nil {
			b, err := marshal(doc(v))
			if err != nil {
				return nil, fmt.Errorf("%w: its redacted copy couldnt be written", ErrUnjudged)
			}
			return append(b, '\n'), nil
		}
	}
	if out, ok, err := jsonLines(in, doc); ok || err != nil {
		return out, err
	}
	if ext == ".json" || ext == ".jsonl" {
		return nil, fmt.Errorf("%w: its name says JSON, and it doesnt parse as JSON", ErrUnjudged)
	}
	if ext == ".yaml" || ext == ".yml" || looksLikeManifest(in) {
		return yamlDocs(in, doc)
	}
	if !redacting {
		return in, nil
	}
	return []byte(text(string(in), 2, true, found)), nil
}

// jsonLines judges a file whose every line holds a JSON document, as a .jsonl file does, and tells if it was one
func jsonLines(in []byte, doc func(any) any) ([]byte, bool, error) {
	var out bytes.Buffer
	n := 0
	for _, l := range strings.Split(strings.TrimRight(string(in), "\n"), "\n") {
		if strings.TrimSpace(l) == "" {
			out.WriteByte('\n')
			continue
		}
		var v any
		if json.Unmarshal([]byte(l), &v) != nil {
			return nil, false, nil
		}
		if _, ok := v.(map[string]any); !ok {
			if _, ok := v.([]any); !ok {
				return nil, false, nil
			}
		}
		b, err := marshal(doc(v))
		if err != nil {
			return nil, true, fmt.Errorf("%w: a line's redacted copy couldnt be written", ErrUnjudged)
		}
		out.Write(b)
		out.WriteByte('\n')
		n++
	}
	return out.Bytes(), n > 0, nil
}

// manifestKey is a top-level apiVersion or kind line, which says a file is a Kubernetes manifest whatever its name
var manifestKey = regexp.MustCompile(`(?m)^(apiVersion|kind):\s*\S`)

// looksLikeManifest tells if text reads as a Kubernetes manifest, an apiVersion and a kind at the top level
func looksLikeManifest(in []byte) bool {
	return len(manifestKey.FindAll(in, 2)) == 2
}

// yamlDocs judges each document of a YAML stream, writing them back as YAML, one --- apart
func yamlDocs(in []byte, doc func(any) any) ([]byte, error) {
	r := k8syaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(in)))
	var out [][]byte
	for i := 1; ; i++ {
		d, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: its YAML document %d couldnt be read", ErrUnjudged, i)
		}
		var v any
		if err := yaml.Unmarshal(d, &v); err != nil {
			return nil, fmt.Errorf("%w: its YAML document %d doesnt parse", ErrUnjudged, i)
		}
		if v == nil {
			continue
		}
		b, err := yaml.Marshal(doc(v))
		if err != nil {
			return nil, fmt.Errorf("%w: its YAML document %d couldnt be written redacted", ErrUnjudged, i)
		}
		out = append(out, b)
	}
	return bytes.Join(out, []byte("---\n")), nil
}

// Result is what File did to one file
type Result struct {
	// Changed tells a value was taken out, or the file was replaced by Unjudged
	Changed bool
	// Unjudged is the reason the file was replaced by Unjudged, empty when it wasnt
	Unjudged string
	// Skipped is why the file was left as it is, a program the run built, empty when it wasnt
	Skipped string
}

// File redacts the file at path in place, readable by the user alone, and tells what it did, with dry true it only tells
// a file it cant judge, any file that isnt text, a .pb snapshot too, is replaced by Unjudged and the reason, only a program the run built,
// an executable ELF or Mach-O file, is left, and a file it cant write is removed, so its words never stay as they were
func File(path string, dry bool) (Result, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return Result{}, err
	}
	if !fi.Mode().IsRegular() {
		return Result{Skipped: "it isnt a regular file"}, nil
	}
	in, err := os.ReadFile(path) //#nosec G304 -- a file of the run folder the caller named
	if err != nil {
		return Result{}, err
	}
	// the one kind of file left as it is, by a declared shape rather than its name: an ELF or Mach-O program the run built, executable
	if isProgram(in) && fi.Mode().Perm()&0o111 != 0 {
		return Result{Skipped: "a program the run built"}, nil
	}
	name := path
	// a placeholder written before is judged as text again, whatever its name, so one that starts like a placeholder but holds more is still judged
	if bytes.HasPrefix(in, []byte(Unjudged)) {
		name = "unjudged.txt"
	}
	in = ansi.ReplaceAll(in, nil)
	out, jerr := NewRun().Redact(name, in)
	res := Result{}
	if jerr != nil {
		out = Stand(jerr)
		res = Result{Changed: true, Unjudged: strings.TrimPrefix(string(out), Unjudged+", ")}
	} else {
		// a file only reformatted, as a JSON or YAML document comes out, isnt a change, but only when its raw text holds no secret either,
		// since what is kept then is the file as it is, its comments, what follows a document's end and every duplicate key
		norm, nerr := judge(name, in, false, nil)
		if nerr == nil && bytes.Equal(norm, out) && rawText(string(in)) == string(in) {
			return Result{}, nil
		}
		res.Changed = true
	}
	if dry {
		return res, nil
	}
	if err := writeOver(path, out); err != nil {
		if os.Remove(path) != nil {
			_ = os.Truncate(path, 0)
		}
		return res, err
	}
	return res, nil
}

// isText tells if b is text: valid UTF-8 with no control character but tab, newline, carriage return and the escape of a terminal color,
// anything else, like protobuf or a NUL, isnt, so it is never judged by words its bytes could hide
func isText(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	for _, c := range b {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' && c != 0x1b || c == 0x7f {
			return false
		}
	}
	return true
}

// isProgram tells if a file is an ELF or Mach-O program
func isProgram(b []byte) bool {
	for _, m := range [][]byte{{0x7f, 'E', 'L', 'F'}, {0xcf, 0xfa, 0xed, 0xfe}, {0xce, 0xfa, 0xed, 0xfe}, {0xca, 0xfe, 0xba, 0xbe}} {
		if bytes.HasPrefix(b, m) {
			return true
		}
	}
	return false
}

// writeOver writes text to a new file beside path, mode 0600, and renames it over path
func writeOver(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".redact-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
