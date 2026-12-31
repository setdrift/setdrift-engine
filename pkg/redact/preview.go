// replaces, before an object is judged, each value the gatekeeper would stop on as it reads it, so the collector never sends a snapshot the gatekeeper locks down on
// the gatekeeper decodes every encoded piece of every key and string of a manifest, base64, base32 or hex, inflates what is compressed and looks again, up to 4 layers,
// from one budget of 8 MiB for the manifest (its MaxInflate) and one of 32 MiB for the snapshot (its MaxSnapshotInflate), and stops on a credential, a stream that would run past a budget, or a value still encoded past the layers
// the collector reads each value the same way, by the same rules, from budgets half as large, one for the object and one for the snapshot (SnapshotBudget in redact.go), so what it keeps never runs the gatekeeper's budgets out
// a value with a credential under its encodings is redacted as a secret, one it couldnt read in full or still encoded past the layers is replaced as not checked, VALUE_NOT_CHECKED, and never kept as it is
// the gatekeeper's code is its own, it shares nothing with the collector, internal/redactparity checks the two agree

package redact

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"setdrift.io/setdrift-engine/internal/workcount"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

const (
	// maxFieldInflate is the most one object's strings may inflate as the gatekeeper reads them, half the gatekeeper's limit for a manifest
	maxFieldInflate = 4 << 20
	// maxSnapshotInflate is the most the strings of all the objects of one snapshot may inflate as the gatekeeper reads them, half the gatekeeper's limit for a snapshot
	maxSnapshotInflate = 16 << 20
	// maxJudgeInflate is the most the judging after this may gunzip, each time it reads one object's strings, see judgeInflates below
	maxJudgeInflate = 4 << 20
	// previewLayers is how many layers of encoding the gatekeeper looks under, its maxPeel
	previewLayers = 4
	// minRun is the shortest run of base64 characters the gatekeeper decodes, its minRun
	minRun = 40
)

// the reasons a value that couldnt be judged in full is replaced, each starts what redactEmbedded tells apart from a secret by notChecked
const (
	// tooLarge is a compressed value that would inflate past what may be inflated for it
	tooLarge = "too large to check once inflated"
	// tooDeep is a value still encoded once as many layers as the gatekeeper reads were taken off
	tooDeep = "encoded too deep to check"
)

// encodedWhy is what follows why a value is a secret when the secret was found under its encodings
const encodedWhy = " under its encoding"

// previewInflate takes an object about to be judged and replaces each encoded piece the gatekeeper would stop on as it reads it, in every key and string of it, and an annotation the gatekeeper would stop on as it reads it for a Secret's copy
// left is what the snapshot has left for it, it gives back what the gatekeeper will inflate reading what is kept, at most left and maxFieldInflate
// it calls redact with each path and why, and goes in sorted order, so the same object gives the same redactions every run
// a key the gatekeeper would stop on, or that is a credential itself, is renamed to a stand-in, redacted-key, so neither the key nor a path holding it leaves the cluster
func previewInflate(obj map[string]any, left int, redact func(path, why string)) int {
	b := &budget{bytes: min(left, maxFieldInflate)}
	start := b.bytes
	// judging is what judgeInflates reads for, its own budget
	judging := &budget{bytes: maxJudgeInflate}
	// read runs f with what b has left and tells why it stopped, empty when it didnt, what f inflated is given back to b when it stopped
	read := func(f func()) string {
		left := b.bytes
		b.refused, b.ranOut, b.sealed = 0, false, false
		f()
		if b.refused == 0 {
			return ""
		}
		b.bytes = left
		if b.sealed {
			return tooDeep
		}
		return tooLarge
	}
	// stops takes a string and gives it back with each encoded piece the gatekeeper would stop on replaced, and why, empty when it would pass it all
	// an annotation's value the gatekeeper would stop on as it reads it for a Secret's copy is replaced whole, as that reads all of it
	// the string as its given back is read once more, so a piece that only forms once another is replaced is read too, and when that stops its replaced whole
	var piecesStop func(s string, annotation bool) (string, string)
	// the gatekeeper reads a string with its JSON and percent escapes taken out too, so the string as its given back is read that way, and replaced whole when that stops
	stops := func(s string, annotation bool) (string, string) {
		out, why := piecesStop(s, annotation)
		if out == Placeholder {
			return out, why
		}
		// reading it with its escapes taken out, as often as they were put in, then that with its percent escapes taken out, invoking unescapedAll and unescaped, theyre defined below
		u, _ := unescapedAll(out)
		var found string
		w := read(func() {
			// each credential shape in it the string as it is doesnt show is judged, one the string shows already was judged where it is, as a CRD's description shows a key's layout, invoking unshownShape, its defined below
			if u != out {
				if why := unshownShape(out, u, unescapeShown); why != "" {
					found = why + encodedWhy
				}
				if found == "" {
					found = lookPieces(u, previewLayers, b)
				}
			}
			if p, ok := unescaped(u, true); ok && found == "" && b.refused == 0 {
				if why := unshownShape(out, p, percentShown); why != "" {
					found = why + encodedWhy
				}
				if found == "" {
					found = lookPieces(p, previewLayers, b)
				}
			}
		})
		if w != "" || found != "" {
			return Placeholder, cmp.Or(why, w, found)
		}
		return out, why
	}
	piecesStop = func(s string, annotation bool) (string, string) {
		// checking if its an annotation's value the gatekeeper would stop on read whole, invoking previewCopy, its defined below
		if annotation {
			if why := read(func() { previewCopy(s, previewLayers, b) }); why != "" {
				return Placeholder, why
			}
		}
		// checking if its too short to hold a piece
		if len(s) < minRun {
			return s, ""
		}
		left := b.bytes
		var out strings.Builder
		why, last := "", 0
		// going over each piece, invoking piecesIn and lookPiece, theyre defined below
		for _, p := range piecesIn(s) {
			var found string
			w := read(func() { found = lookPiece(p.text, previewLayers, b) })
			if w == "" {
				w = found
			}
			if w == "" {
				continue
			}
			if why == "" {
				why = w
			}
			out.WriteString(s[last:p.start])
			out.WriteString(Placeholder)
			last = p.end
		}
		// checking if a piece was replaced, if not what was read is what the gatekeeper reads
		if why == "" {
			return s, ""
		}
		out.WriteString(s[last:])
		s = out.String()
		// reading what is given back as the gatekeeper will, from the budget as it was
		b.bytes = left
		var found string
		if w := read(func() {
			found = lookPieces(s, previewLayers, b)
			if annotation && b.refused == 0 {
				previewCopy(s, previewLayers, b)
			}
		}); w != "" || found != "" {
			return Placeholder, why
		}
		return s, why
	}
	// check takes a string and gives it back with what stops the gatekeeper replaced, then each gzipped word the judging after this would inflate past judging, and why, invoking judgeInflates, its defined below
	check := func(s string, annotation bool) (string, string) {
		out, why := stops(s, annotation)
		if kept, w := judgeInflates(out, judging); w != "" {
			out = kept
			if why == "" {
				why = w
			}
		}
		return out, why
	}
	// invoking previewWalk, its defined below
	previewWalk(obj, "", false, check, redact)
	return start - b.bytes
}

// maxShown is the most credential shapes unshownShape tells apart in one string, past it every shape left in the unescaped string is judged
const maxShown = 64

// unshownShape takes a string and the same string with its escapes taken out, and tells why the second holds a credential shape the first doesnt show, empty when it holds none
// a shape the string shows as it is, its own escapes taken out, matches one shape of the unescaped string, so a real key written as \u escapes beside an example key, or beside a description showing a key's layout, is still found
// shapes are told apart by their text, each one the string shows counts once, so a shown example never hides another shape of its kind, and one an escape after it breaks hides nothing
// unescapeShown and percentShown write a shown shape's text as the unescaped string holds it, with its escapes taken out, and then its percent escapes too
func unescapeShown(t string) string { u, _ := unescapedAll(t); return u }

func percentShown(t string) string { p, _ := unescaped(unescapeShown(t), true); return p }

// norm writes a shape the string shows as the unescaped string would hold it, unescapeShown or percentShown
func unshownShape(s, u string, norm func(string) string) string {
	// checking if the unescaped string holds no shape, if so theres none to tell apart, and the string's own shapes arent counted
	all := matchValue(u)
	if all == "" {
		return ""
	}
	// checking if the string shows none, if so every shape in the unescaped one is judged
	why, start, end := valueSpan(s)
	if why == "" {
		return all
	}
	// counting the shapes the string shows by their text, as the unescaped string would hold them, replacing each as its counted so the next is found, as scrubLine does
	shown := map[string]int{}
	for range maxShown {
		if why == "" {
			break
		}
		shown[norm(s[start:end])]++
		s = s[:start] + Placeholder + s[end:]
		why, start, end = valueSpan(s)
	}
	// going over the shapes of the unescaped string, the first the string doesnt show names it
	for range maxShown {
		why, start, end := valueSpan(u)
		if why == "" {
			return ""
		}
		t := u[start:end]
		if shown[t] == 0 {
			return why
		}
		shown[t]--
		u = u[:start] + Placeholder + u[end:]
	}
	// checking if a shape is left past those told apart, if so its judged as it is, as it couldnt be told apart
	return matchValue(u)
}

// judgeOnly takes an object found inside another, a copy in an annotation, and replaces each gzipped word the judging would inflate past what b has left, as previewInflate does for the object it was in
// the copy is judged like an object, so without this its words could gunzip without end
func judgeOnly(obj map[string]any, b *budget, redact func(path, why string)) {
	previewWalk(obj, "", false, func(s string, _ bool) (string, string) { return judgeInflates(s, b) }, redact)
}

// previewWalk goes through every key and string of v, in sorted order, giving each to check, and calls redact with each path and why check gave, annotation says v is an annotation's value
// a key check would change, or that is a credential itself, is renamed to a stand-in with what it holds, invoking keyStops, its defined below
func previewWalk(v any, path string, annotation bool, check func(s string, annotation bool) (string, string), redact func(path, why string)) any {
	switch n := v.(type) {
	case map[string]any:
		// going through the keys in sorted order
		for _, k := range slices.Sorted(maps.Keys(n)) {
			if why := keyStops(k, check); why != "" {
				name := freeStandIn(n)
				n[name] = n[k]
				delete(n, k)
				k = name
				redact(joinPath(path, k), why)
			}
			n[k] = previewWalk(n[k], joinPath(path, k), path == "metadata.annotations", check, redact)
		}
	case []any:
		for i := range n {
			n[i] = previewWalk(n[i], fmt.Sprintf("%s[%d]", path, i), false, check, redact)
		}
	case string:
		// checking if the string would stop the gatekeeper, or the judging, if so whats replaced is recorded
		if out, why := check(n, annotation); why != "" {
			redact(path, why)
			// checking if its a value of binaryData, if so its replaced with the placeholder in base64, as binaryData holds only base64
			if strings.HasPrefix(path, "binaryData.") {
				return base64.StdEncoding.EncodeToString([]byte(Placeholder))
			}
			return out
		}
	}
	return v
}

// keyStops tells why a key is renamed, check would change it, or its a credential itself, empty when its kept
func keyStops(k string, check func(string, bool) (string, string)) string {
	// invoking matchValue to check if the key itself is a credential, as the gatekeeper reads keys like values, its defined in patterns.go
	// a key shorter than 16 with no @, like most, holds none of the shapes the gatekeeper finds
	if len(k) >= 16 || strings.Contains(k, "@") || strings.Contains(k, "%40") {
		if why := matchValue(k); why != "" {
			return "a key that is " + why
		}
	}
	_, why := check(k, false)
	return why
}

// joinPath gives back a key's path under its parent's
func joinPath(path, k string) string {
	if path == "" {
		return k
	}
	return path + "." + k
}

// freeStandIn gives back the first stand-in, redacted-key, redacted-key-2 and on, that isnt a key of m already, invoking standInFor, its defined in label.go
func freeStandIn(m map[string]any) string {
	for n := 1; ; n++ {
		if _, taken := m[standInFor(n)]; !taken {
			return standInFor(n)
		}
	}
}

// piece is a stretch of a string that can be encoded, as the gatekeeper's pieces finds them: a run of base64 characters, or a block of lines wrapped at one width, its text with the line breaks and indentation taken out
type piece struct {
	start, end int
	text       string
}

// piecesIn finds the stretches of s the gatekeeper decodes: each block of wrapped lines, and each run of at least minRun base64 characters, with up to two = after, outside the blocks
// a block is two or more lines of base64 characters alone, all as long as the first, 16 or more, but the last, which can be shorter and end in =, read joined, its lines read alone too when their width isnt a multiple of 4
// it scans by hand, a regular expression took half the redactor's time on a large cluster
func piecesIn(s string) []piece {
	workcount.Add(len(s))
	var out []piece
	blocks := blocksIn(s)
	next := 0
	for i := 0; i < len(s); {
		// checking if a block starts here, if so its added, and the runs inside it skipped unless theyre to be read alone
		if next < len(blocks) && i >= blocks[next].start {
			b := blocks[next]
			out = append(out, b.piece)
			next++
			if !b.alone {
				i = max(i, b.end)
				continue
			}
		}
		if !runByte(s[i]) {
			i++
			continue
		}
		j := i
		for j < len(s) && runByte(s[j]) {
			j++
		}
		// checking if its long enough, if so the padding after it is part of it
		if j-i >= minRun {
			end := j
			for end < len(s) && end-j < 2 && s[end] == '=' {
				end++
			}
			out = append(out, piece{i, end, s[i:end]})
			j = end
		}
		i = j
	}
	return out
}

// wrapped is one block of wrapped lines, alone says its lines are read on their own too
type wrapped struct {
	piece
	alone bool
}

// blocksIn finds the blocks of wrapped lines in s, in order, as piecesIn describes them
func blocksIn(s string) []wrapped {
	workcount.Add(len(s))
	var out []wrapped
	// line is a line thats base64 characters alone, its start, end and whether it ends in =
	type line struct {
		start, end int
		padded     bool
	}
	var run []line
	// flush ends a run of such lines, taking the blocks out of it
	flush := func() {
		for i := 0; i < len(run); {
			width := run[i].end - run[i].start
			// checking if the line is padded, if so it can only end a block
			if run[i].padded {
				i++
				continue
			}
			// the lines as long as the first, unpadded, then one that can be shorter or padded
			j := i + 1
			for j < len(run) && !run[j].padded && run[j].end-run[j].start == width {
				j++
			}
			if j < len(run) && run[j].end-run[j].start <= width {
				j++
			}
			// checking if its two lines where the second starts a block of its own, if so the first is a line alone
			if j == i+2 && j < len(run) && !run[i+1].padded && run[j].end-run[j].start == run[i+1].end-run[i+1].start {
				i++
				continue
			}
			var text strings.Builder
			for _, l := range run[i:j] {
				text.WriteString(s[l.start:l.end])
			}
			// checking if its a block, two lines or more, each 16 or more but the last, and minRun characters or more in all
			if j-i >= 2 && width >= 16 && text.Len() >= minRun {
				t := text.String()
				out = append(out, wrapped{piece{run[i].start, run[j-1].end, t}, width%4 != 0 || len(strings.TrimRight(t, "="))%4 == 1})
				i = j
				continue
			}
			i++
		}
		run = run[:0]
	}
	for start := 0; start < len(s); {
		end := strings.IndexByte(s[start:], '\n')
		if end < 0 {
			end = len(s)
		} else {
			end += start
		}
		// taking off the indentation and the spaces and carriage return at the end
		a, z := start, end
		for a < z && (s[a] == ' ' || s[a] == '\t') {
			a++
		}
		for z > a && (s[z-1] == ' ' || s[z-1] == '\t' || s[z-1] == '\r') {
			z--
		}
		// checking if the line is base64 characters alone, with up to two = at its end
		k := z
		for k > a && z-k < 2 && s[k-1] == '=' {
			k--
		}
		ok := k > a
		for p := a; p < k && ok; p++ {
			ok = runByte(s[p])
		}
		if ok {
			run = append(run, line{a, z, k < z})
		} else {
			flush()
		}
		start = end + 1
	}
	flush()
	return out
}

// runByte tells if c is a base64 character the gatekeeper decodes, a letter, a digit, + or /
func runByte(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '+' || c == '/'
}

// decodingsOf takes a piece's text and gives back the bytes under each encoding its shape fits, as the gatekeeper decodes it: hex when its hex, base32 and base64 when its in the base32 alphabet, base64 otherwise, padded or not
// hexShape and base32Shape are defined in decode.go
func decodingsOf(t string) [][]byte {
	if hexShape.MatchString(t) {
		if b, err := hex.DecodeString(t); err == nil {
			return [][]byte{b}
		}
	}
	var out [][]byte
	trimmed := strings.TrimRight(t, "=")
	if base32Shape.MatchString(t) {
		if b, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(trimmed); err == nil {
			out = append(out, b)
		}
	}
	if b, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil {
		out = append(out, b)
	}
	return out
}

// lookPiece reads one piece of a string with layers left, as the gatekeeper's detectIn does, and tells why it would stop on it, a credential or tooDeep, empty when it wouldnt, taking what it inflates from b
// once b says no theres no use reading further, the caller sees that in b
func lookPiece(t string, layers int, b *budget) string {
	for _, raw := range decodingsOf(t) {
		// invoking lookRaw, its defined below
		if why := lookRaw(raw, layers, b); why != "" || b.refused > 0 {
			return why
		}
	}
	return ""
}

// lookRaw reads the bytes a piece decoded to, with the layers the piece's string had left
// with none left, bytes still encoded are tooDeep, invoking deep, its defined below, otherwise theyre read as text and, when theyre compressed, what they inflate to is read too
func lookRaw(raw []byte, layers int, b *budget) string {
	if layers <= 0 {
		return deep(raw, b)
	}
	// invoking lookString to read them as text, its defined below
	if why := lookString(string(raw), layers-1, b); why != "" || b.refused > 0 {
		return why
	}
	// invoking unpack to inflate them when theyre compressed, its defined in copies.go
	if out, ok := unpack(raw, b); ok {
		// invoking lookInflated, its defined below
		return lookInflated(out, layers-1, b)
	}
	return ""
}

// lookInflated reads what a stream inflated to with layers left, and when thats not text, what it inflates to in turn, as the gatekeeper's detectInflated does
// with no layer left, bytes that arent text and still inflate are tooDeep, invoking deep, its defined below
func lookInflated(out []byte, layers int, b *budget) string {
	if why := lookString(string(out), layers, b); why != "" || b.refused > 0 || readable(out) {
		return why
	}
	if layers <= 0 {
		return deep(out, b)
	}
	// a weak stream thats cut short or holds a bad code has what came out read as text and is read no further, as the gatekeeper does
	next := stream(out, b)
	if len(next.out) == 0 {
		return ""
	}
	if !next.strong && !next.whole {
		return lookString(string(next.out), layers-1, b)
	}
	return lookInflated(next.out, layers-1, b)
}

// lookString reads decoded text as the gatekeeper's detectText does, with layers left, and tells why it would stop on it
// a credential in it is found by matchValue, which finds every shape the gatekeeper's detector does, then each piece in it is read, then the same with its escapes taken out, as often as they were put in, and then its percent escapes too
// the gatekeeper stops at the first credential, so this does too, the value is replaced and never sent
func lookString(s string, layers int, b *budget) string {
	// invoking matchValue to find a credential in it, its defined in patterns.go, and lookPieces, its defined below
	if why := matchValue(s); why != "" {
		return why + encodedWhy
	}
	if why := lookPieces(s, layers, b); why != "" || b.refused > 0 {
		return why
	}
	// checking if its text, bytes that arent UTF-8 write nothing with escapes, as the gatekeeper's detectText judges
	if !utf8.ValidString(s) {
		return ""
	}
	u, ok := unescapedAll(s)
	if ok {
		if why := matchValue(u); why != "" {
			return why + encodedWhy
		}
		if why := lookPieces(u, layers, b); why != "" || b.refused > 0 {
			return why
		}
	}
	if p, ok := unescaped(u, true); ok {
		if why := matchValue(p); why != "" {
			return why + encodedWhy
		}
		return lookPieces(p, layers, b)
	}
	return ""
}

// lookPieces reads each piece of a string with layers left, and tells why the gatekeeper would stop on one
func lookPieces(s string, layers int, b *budget) string {
	for _, p := range piecesIn(s) {
		if why := lookPiece(p.text, layers, b); why != "" || b.refused > 0 {
			return why
		}
	}
	return ""
}

// deep tells if bytes decoded with no layer left are still encoded, as the gatekeeper's deep does, tooDeep, or why what they inflate to is a credential, empty when neither
// still encoded is text, gzip, bzip2 or zstd that ends cleanly at the bytes' end or ends a member with other bytes after it, a stream of any kind that inflates to text, or one that ends cleanly in bytes that inflate again
// a magic number alone with nothing after is never still encoded, a strong stream cut short is judged by what came out, as a weak one is, text with a split rune or a stray byte still text
func deep(raw []byte, b *budget) string {
	if len(raw) >= 8 && readable(raw) {
		return tooDeep
	}
	// invoking stream, its defined in copies.go
	// a weak stream that ends cleanly in bytes that arent text, or a strong one cut short, is inflated again, up to previewLayers+1 rounds, as the gatekeeper's deep does
	for range previewLayers + 1 {
		s := stream(raw, b)
		if why := matchValue(string(s.out)); why != "" {
			return why + encodedWhy
		}
		// a strong stream that ends cleanly, or whose member ends with bytes after it that arent another, is still encoded, as the gatekeeper's deep judges
		if s.strong && (s.whole || s.follows) {
			return tooDeep
		}
		if len(s.out) < 8 || !s.strong && !s.whole {
			return ""
		}
		// a strong stream cut short is text with a rune split at its end or a stray byte in it, invoking textCutShort, its defined in copies.go
		if readable(s.out) || s.strong && textCutShort(s.out) {
			return tooDeep
		}
		raw = s.out
	}
	return tooDeep
}

// previewCopy reads an annotation's value as the gatekeeper's secretCopy does, JSON for the strings in it, or the whole value as hex or base64, inflated when its compressed, and read again, up to layers deep, taking what it inflates from b
// the gatekeeper reads only some of a JSON document's strings, this reads all of them, so it never counts less
func previewCopy(s string, layers int, b *budget) {
	t := strings.TrimSpace(s)
	if len(t) < 2 {
		return
	}
	// checking if its JSON, if so every string in it is read
	if t[0] == '{' || t[0] == '[' || t[0] == '"' {
		var v any
		if json.Unmarshal([]byte(t), &v) == nil {
			if layers > 0 {
				previewStrings(v, layers-1, b)
			}
			return
		}
	}
	if layers <= 0 {
		return
	}
	// invoking previewRunDecode to take off one encoding as the gatekeeper does, its defined below
	raw, ok := previewRunDecode(t)
	if !ok {
		return
	}
	if out, ok := unpack(raw, b); ok {
		raw = out
	}
	if b.refused > 0 {
		return
	}
	previewCopy(string(raw), layers-1, b)
}

// previewStrings reads every string in decoded JSON with previewCopy
func previewStrings(v any, layers int, b *budget) {
	switch n := v.(type) {
	case string:
		previewCopy(n, layers, b)
	case []any:
		for _, e := range n {
			previewStrings(e, layers, b)
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(n)) {
			previewStrings(n[k], layers, b)
		}
	}
}

// previewRunDecode takes text and gives back the bytes its hex or base64 of, standard or URL, padded or not, wrapped or spaced, as the gatekeeper's decodeRun does, false when its neither
// line breaks and slashes written as JSON escapes, \n and \/, are taken out first, as the gatekeeper does
func previewRunDecode(t string) ([]byte, bool) {
	t = jsonWrapped.Replace(t)
	w := strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, t)
	if len(w) < 12 {
		return nil, false
	}
	// hex comes first, every hex value also reads as base64, invoking hexShape, its defined in decode.go
	if hexShape.MatchString(w) {
		if b, err := hex.DecodeString(w); err == nil {
			return b, true
		}
	}
	trimmed := strings.TrimRight(w, "=")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(trimmed); err == nil {
			return b, true
		}
	}
	return nil, false
}

// judgeInflates takes a string and gives it back with each word the judging after this would gunzip replaced once judging, what one object's judging may gunzip, runs out, and why, empty when none was
// the judging decodes each encoded word of a value, hex, base32 or base64, and gunzips it up to maxGunzip (decodedText in decode.go), many words of a small value could gunzip gigabytes
// this counts each word as the judging reads it, every decoding that starts like gzip, so one pass of the judging over the object gunzips at most maxJudgeInflate, and what doesnt fit is replaced as tooLarge
func judgeInflates(s string, judging *budget) (string, string) {
	workcount.Add(len(s))
	var out strings.Builder
	why, last := "", 0
	// going over each word the judging decodes, invoking wordsIn, its defined below
	for _, w := range wordsIn(s) {
		word := s[w[0]:w[1]]
		need := 0
		// fresh is what a Reading inflated for the word and the places it charged, kept once the word fits
		var fresh []keptRead
		// going over each decoding that fits it, as decodedText tries them, and counting what each that starts like gzip inflates to
		for _, d := range decoders {
			// checking if its gzip, without decoding all of it, invoking gzipStart, its defined below
			if !gzipStart(d.name, word) {
				continue
			}
			limit := max(0, min(judging.bytes-need, maxGunzip)) + 1
			if judging.read == nil {
				raw, ok := d.decode(word)
				if ok {
					need += gunzipSize(raw, limit)
				}
				continue
			}
			// a Reading charges each place a word comes once, and inflates each word once, invoking place and wordKey, theyre defined in reading.go
			place := judging.read.place(w[0], d.name)
			if judging.read.charged[place] {
				continue
			}
			in := judging.read.words[wordKey(d.name, word)]
			if in == nil {
				raw, ok := d.decode(word)
				if !ok {
					continue
				}
				// what came out is kept once the word fits, so the looks after this read it without inflating it again
				in = judging.read.inflate(raw, limit)
				fresh = append(fresh, keptRead{wordKey(d.name, word), in})
			}
			// a word the object had no room for before has none now
			if in.spent {
				need += limit
			} else {
				need += len(in.out)
			}
			fresh = append(fresh, keptRead{key: place})
		}
		// checking if it fits, if so its taken from what is left, a word that doesnt fit is replaced and takes nothing, so a shorter one after it can still fit
		if need <= judging.bytes {
			judging.bytes -= need
			for _, f := range fresh {
				if f.in == nil {
					judging.read.charged[f.key] = true
				} else {
					judging.read.words[f.key] = f.in
				}
			}
			continue
		}
		// a Reading has no gatekeeper's reading before it bounding the strings it gets, so a word that doesnt fit takes what is left, and what measuring the next words inflates stays bounded
		if judging.read != nil {
			judging.bytes = 0
		}
		if why == "" {
			why = tooLarge
		}
		out.WriteString(s[last:w[0]])
		out.WriteString(Placeholder)
		last = w[1]
	}
	if why == "" {
		return s, ""
	}
	out.WriteString(s[last:])
	return out.String(), why
}

// wordsIn finds the words the judging decodes, as encodedWords in decode.go finds them but every one of them, and the whole of a string thats one word
func wordsIn(s string) [][2]int {
	workcount.Add(len(s))
	var out [][2]int
	start := -1
	for i := 0; i <= len(s); i++ {
		if i < len(s) && encodedByte(s[i]) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 && i-start >= minDecoded {
			end := i
			for end < len(s) && end-i < 6 && s[end] == '=' {
				end++
			}
			out = append(out, [2]int{start, end})
			i = end - 1
		}
		start = -1
	}
	return out
}

// gzipStart tells if a word under an encoding starts with gzip's magic number, 1f 8b, which is H4s in base64, 1f8b in hex and D6F in base32
func gzipStart(encoding, word string) bool {
	switch encoding {
	case "hex":
		return len(word) > 4 && strings.EqualFold(word[:4], "1f8b")
	case "base32":
		return strings.HasPrefix(word, "D6F")
	}
	return strings.HasPrefix(word, "H4s")
}

// gunzipSize gives back how many bytes gzip bytes inflate to, up to limit, as gunzip in decode.go reads them
func gunzipSize(raw []byte, limit int) int {
	r, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return 0
	}
	n, _ := io.Copy(io.Discard, io.LimitReader(r, int64(limit)))
	return int(n)
}

// notChecked tells if why says a value was replaced because it couldnt be judged in full, not because it looked like a secret
func notChecked(why string) bool {
	return strings.HasPrefix(why, notJudged) || strings.HasPrefix(why, tooLarge) || strings.HasPrefix(why, tooDeep)
}

// jsonWrapped takes out the line breaks base64 is wrapped at when theyre written as JSON escapes, \n, \r and \t, and writes \/ as the slash it is, as the gatekeeper's decodeRun does
var jsonWrapped = strings.NewReplacer(`\n`, "", `\r`, "", `\t`, "", `\/`, "/")

// maxUnescape is how many times unescapedAll takes escapes out, so an escape escaped again, \\u0041 for \u0041, is read as what it writes, three is past what JSON inside JSON inside YAML writes
const maxUnescape = 3

// unescapedAll gives back a string with its escapes taken out, as unescaped does without percent, again and again until none is left or maxUnescape times, true when that changed it
func unescapedAll(s string) (string, bool) {
	changed := false
	for range maxUnescape {
		next, ok := unescaped(s, false)
		if !ok {
			break
		}
		s, changed = next, true
	}
	return s, changed
}

// unescaped gives back a string with its escapes taken out, or with percent its percent escapes, %2F and the like, true when that changed it
// the escapes are JSON's, \n, \r, \t, \/, \", \\ and \uXXXX, YAML's and C's \xXX and \UXXXXXXXX, and HTML's character references, &#65; and &#x41;, every way a value's text can write a character another way
// a value can hold JSON text written by hand, base64 wrapped at 76 columns with \n as base64 | jq -Rs writes it, or a slash escaped as \/, which would split it into runs read alone, or base64 percent-encoded for a URL
// as the gatekeeper's unescaped does, see internal/gatekeeper/contract/budget.go
func unescaped(s string, percent bool) (string, bool) {
	workcount.Add(len(s))
	if percent && !strings.Contains(s, "%") || !percent && !strings.Contains(s, `\`) && !strings.Contains(s, "&#") {
		return s, false
	}
	var b strings.Builder
	b.Grow(len(s))
	changed := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case !percent && c == '\\' && i+1 < len(s):
			switch e := s[i+1]; e {
			case 'n', 'r', 't', '/', '"', '\\':
				switch e {
				case 'n':
					e = '\n'
				case 'r':
					e = '\r'
				case 't':
					e = '\t'
				}
				b.WriteByte(e)
				i++
				changed = true
				continue
			case 'u':
				// invoking hex4, its defined below, a high surrogate takes the low one after it
				if r, ok := hex4(s, i+2); ok {
					i += 5
					if utf16.IsSurrogate(r) {
						if lo, ok := hex4(s, i+3); ok && s[i+1] == '\\' && s[i+2] == 'u' && utf16.DecodeRune(r, lo) != unicode.ReplacementChar {
							r = utf16.DecodeRune(r, lo)
							i += 6
						}
					}
					b.WriteRune(r)
					changed = true
					continue
				}
			case 'x':
				// two hex digits, a byte
				if i+4 <= len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
						b.WriteByte(byte(v))
						i += 3
						changed = true
						continue
					}
				}
			case 'U':
				// eight hex digits, a character
				if i+10 <= len(s) {
					if v, err := strconv.ParseUint(s[i+2:i+10], 16, 32); err == nil && v <= unicode.MaxRune {
						b.WriteRune(rune(v))
						i += 9
						changed = true
						continue
					}
				}
			}
		case !percent && c == '&' && i+3 < len(s) && s[i+1] == '#':
			// invoking charRef, its defined below
			if r, n, ok := charRef(s[i+2:]); ok {
				b.WriteRune(r)
				i += 1 + n
				changed = true
				continue
			}
		case percent && c == '%' && i+2 < len(s):
			if v, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(v))
				i += 2
				changed = true
				continue
			}
		}
		b.WriteByte(c)
	}
	return b.String(), changed
}

// charRef reads an HTML character reference after its &#, decimal or x then hex, up to 8 digits, then ;, and gives back the character and how many bytes it took
func charRef(s string) (rune, int, bool) {
	base, start := 10, 0
	if s != "" && (s[0] == 'x' || s[0] == 'X') {
		base, start = 16, 1
	}
	end := start
	for end < len(s) && end-start < 8 && (s[end] >= '0' && s[end] <= '9' || base == 16 && (s[end]|0x20 >= 'a' && s[end]|0x20 <= 'f')) {
		end++
	}
	if end == start || end >= len(s) || s[end] != ';' {
		return 0, 0, false
	}
	v, err := strconv.ParseUint(s[start:end], base, 32)
	if err != nil || v > unicode.MaxRune {
		return 0, 0, false
	}
	return rune(v), end + 1, true
}

// hex4 reads the four hex digits at s[i:], as a \u escape holds them
func hex4(s string, i int) (rune, bool) {
	if i+4 > len(s) {
		return 0, false
	}
	v, err := strconv.ParseUint(s[i:i+4], 16, 16)
	return rune(v), err == nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
