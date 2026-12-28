// refuses a yaml file whose aliases expand past a budget, before anything decodes it, so a file of nested aliases cant grow a read to gigabytes of memory
// sigs.k8s.io/yaml already refuses one, with its excessive aliasing check, but kustomize's kyaml decodes plugin configs and patches without that check, so kbuild runs this on every file it hands kustomize

package collect

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	yaml "go.yaml.in/yaml/v3"
)

// maxAliasNodes is the most the aliases in a file can add to it once expanded, past the nodes written in it
// kustomize builds up to about 1.7 KB of heap for each node it decodes, so a million is about 1.7 GB at most
// kbuild caps a whole build at the same million, adding a file's nodes each time kustomize reads it, see MaxBuildAliasNodes, so no one file can pass that cap alone
const maxAliasNodes = 1_000_000

// MaxBuildAliasNodes is the most the aliases in every file a build reads can add, all reads counted, so files each just under maxAliasNodes, or one base read by many overlays, cant add up to gigabytes
const MaxBuildAliasNodes = maxAliasNodes

// maxAliasBytes is the most the aliases in a file can add to the bytes of its strings once expanded, past the bytes written in it
// a node count treats a string as one node whatever its size, but sigs.k8s.io/yaml and kustomize copy an aliased string once per alias, so a 60 MB string named by 100 aliases would be 6 GB
// they hold about 4 copies of each byte as they decode, the yaml value, its json and the decoded object, so 64 MiB is about 256 MiB of heap at most
const maxAliasBytes = 64 << 20

// MaxBuildAliasBytes is the most the aliases in every file a build reads can add to the bytes of their strings, all reads counted, about 1 GiB of heap at most, as maxAliasBytes has it
const MaxBuildAliasBytes = 256 << 20

// nestedDepth is how many strings deep the check goes, a patch in an inline PatchTransformer config in a Kustomization is two
const nestedDepth = 3

// kyamlSeparator splits documents the way kyaml's ByteReader does, see splitDocuments in sigs.k8s.io/kustomize/kyaml/kio/byteio_reader.go
var kyamlSeparator = regexp.MustCompile(`\n---.*\n`)

// AliasError means a file's yaml aliases expand past the budget, it names only the file, never what is in it
type AliasError struct {
	Path string
}

// Error builds the message
func (e *AliasError) Error() string {
	return e.Path + ": its yaml aliases" + aliasBudget
}

// aliasBudget ends a message about yaml refused for its aliases, maxAliasNodes and maxAliasBytes in plain words
const aliasBudget = " expand past the read's limit of a million more nodes or 64 MiB more text than is written"

// AliasFileReason takes a file's path, and gives back why a Kustomization that can read it is refused when its yaml aliases expand past the budget
func AliasFileReason(path string) string {
	return path + " holds yaml aliases that" + aliasBudget
}

// BuildAliasReason is why a build is refused when the files it reads, each read counted, hold aliases adding more than MaxBuildAliasNodes or MaxBuildAliasBytes, in plain words
const BuildAliasReason = "the yaml aliases in the files it reads add up past the read's limit for a build, a million more nodes or 256 MiB more text than is written"

// RefuseAliases takes a file's path and contents, and gives back an AliasError when its yaml aliases expand past the budget
// a file that doesnt parse as yaml passes, unless kyaml would read part of it and that part holds anchors and aliases, then its a SyntaxError
func RefuseAliases(path string, data []byte) error {
	_, err := AliasesAdd(path, data)
	return err
}

// Added is what a file's aliases add once expanded, past what is written in it
type Added struct {
	// Nodes is the nodes they add
	Nodes int64
	// Bytes is the bytes they add to the file's strings, keys included
	Bytes int64
}

// AliasesAdd takes a file's path and contents, and gives back what its aliases add once expanded, an AliasError when thats past the budget, or a SyntaxError when a part holding anchors and aliases doesnt parse, so they cant be counted
func AliasesAdd(path string, data []byte) (Added, error) {
	// invoking aliasesAdd to count the expanded nodes and bytes, its defined below
	a, err := aliasesAdd(data)
	var perr *parseError
	switch {
	case errors.As(err, &perr):
		return a, &SyntaxError{Path: path, Line: perr.line}
	case err != nil:
		return a, &AliasError{Path: path}
	}
	return a, nil
}

// SyntaxError means a file holding yaml anchors and aliases doesnt parse, so what they add cant be counted, it names only the file and the line, never what is in it
type SyntaxError struct {
	Path string
	// Line is the line in the file the parser stopped at, 0 when it doesnt say
	Line int
}

// Error builds the message
func (e *SyntaxError) Error() string {
	return e.Path + ": " + (&parseError{line: e.Line}).Error()
}

// parseError means a part of yaml holding anchors and aliases doesnt parse, at line, its line in the whole data, 0 when the parser doesnt say
type parseError struct {
	line int
}

// Error builds the message, the line only, since the parser's own text can quote the content
func (e *parseError) Error() string {
	if e.line > 0 {
		return fmt.Sprintf("yaml doesn't parse at line %d"+contentLeftOut, e.line)
	}
	return "yaml doesn't parse" + contentLeftOut
}

// contentLeftOut ends a message about yaml that doesnt parse
const contentLeftOut = " (content left out of this error, as it may hold secrets)"

// errOver means yaml's aliases expand past maxAliasNodes or maxAliasBytes
var errOver = errors.New("its yaml aliases" + aliasBudget)

// aliasesOver tells if yaml documents expand, once each alias is replaced by the node it names, past the budget, or hold anchors and aliases in a part that doesnt parse, so they cant be counted
func aliasesOver(data []byte) bool {
	// invoking aliasesAdd, its defined below
	_, err := aliasesAdd(data)
	return err != nil
}

// aliasesAdd gives back what yaml documents add once each alias is replaced by the node it names, past what is written, and errOver if thats past maxAliasNodes or maxAliasBytes, or a parseError when a part holding anchors and aliases doesnt parse
// it counts the documents two ways, as yaml.v3 decodes a stream and as kyaml's ByteReader splits one, since a document end or bad line stops the first but not the second, and gives back the larger
// parsing into yaml.Node keeps each alias as one node pointing at its anchor, so the parse is as big as the file, and the count is memoized per node, so it is linear too
// the first parse is counted and dropped before the second is made, so only one is in memory at a time
func aliasesAdd(data []byte) (Added, error) {
	// invoking mayAlias to skip a file with no anchor and alias at all, its defined below
	if !mayAlias(data) {
		return Added{}, nil
	}
	// invoking streamDocs and kyamlDocs to parse the two ways, and added to count each, theyre defined below
	docs, whole := streamDocs(data, false)
	n, over := added(docs)
	if over {
		return n, errOver
	}
	// checking if kyaml would read the same documents, the stream parsed to its end and kyaml wouldnt split it or change its line ends, if so kyaml reads its first document, which is counted already, so the second parse is skipped
	if whole && bytes.IndexByte(data, '\r') < 0 && !kyamlSeparator.Match(data) {
		return n, nil
	}
	chunks, err := kyamlDocs(data, false)
	if err != nil {
		return n, err
	}
	m, over := added(chunks)
	a := Added{Nodes: max(n.Nodes, m.Nodes), Bytes: max(n.Bytes, m.Bytes)}
	if over {
		return a, errOver
	}
	return a, nil
}

// mayAlias tells if data holds an alias naming an anchor it holds, a * and a & each where a node starts and before the same name, without parsing it
// anything in quotes or comments counts too, and data in utf-16 or utf-32 is checked as it decodes, see views
func mayAlias(data []byte) bool {
	// invoking views for each way a parser could decode data, its defined below
	for _, v := range views(data) {
		anchors := map[string]bool{}
		// invoking tokens to collect each anchor's name, then to find an alias naming one, its defined below
		tokens(v, '&', false, func(name string) bool { anchors[name] = true; return false })
		if len(anchors) > 0 && tokens(v, '*', false, func(name string) bool { return anchors[name] }) {
			return true
		}
	}
	return false
}

// mayHide tells if a string in data, once data is parsed as yaml, could hold an alias naming an anchor it holds, without parsing data
// such a string is written in data as it decodes, but for where it starts, so a * and a & before the same name count after any byte, and for escapes, which only a double-quoted string has, so a backslash counts only with a double quote
// an escape alone cant write an alias, so with a double quote a & and a * still have to be there, each written or escaped, and the name after either can be escaped, so any name counts, see hexEscapes
// a tag counts too, since a !!binary string decodes from base64 into any bytes, so a ! anywhere counts, a %TAG handle or a verbatim tag included
// a string with none of these, like an annotation or a json file holding \", is never parsed for its strings, so its check costs a scan
// data in utf-16 or utf-32 is checked as it decodes, see views
func mayHide(data []byte) bool {
	// invoking views, its defined below
	for _, v := range views(data) {
		if bytes.IndexByte(v, '!') >= 0 {
			return true
		}
		// invoking hexEscapes, its defined below
		if bytes.IndexByte(v, '\\') >= 0 && bytes.IndexByte(v, '"') >= 0 {
			amp, star, other := hexEscapes(v)
			if other || (amp || bytes.IndexByte(v, '&') >= 0) && (star || bytes.IndexByte(v, '*') >= 0) {
				return true
			}
		}
		anchors := map[string]bool{}
		// invoking tokens to collect each anchor's name, then to find an alias naming one, its defined below
		tokens(v, '&', true, func(name string) bool { anchors[name] = true; return false })
		if len(anchors) > 0 && tokens(v, '*', true, func(name string) bool { return anchors[name] }) {
			return true
		}
	}
	return false
}

// hexEscapes tells if data holds a \x, \u or \U escape writing a &, a *, or a byte a string parsed again could make an escape of, a backslash, x, u, U or a hex digit
// a string a parse decodes can hold a string parsed again, a patch's json in a plugin config, so an escape written by escapes, like \\\x7826, is caught by its parts
// each backslash is checked, an escaped one too, so \\x26, which decodes to \x26, counts as a &
// a backslash before a line break counts as other too, since in a double-quoted string thats an escaped line break, which drops the break and the indent after it, so \\\ then a break and x26 decodes to \x26, and spaces or tabs before a break count too, since a fold strips them and a blank line after leaves a backslash before a break, and so does a line break escape after two backslashes, \\\n, which decodes to a backslash and a break for a string parsed again
func hexEscapes(data []byte) (amp, star, other bool) {
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' || i+1 >= len(data) {
			continue
		}
		// invoking lineBreak for a raw line break after the backslash and any spaces or tabs, which a fold strips before a break, its defined below
		if lineBreak(bytes.TrimLeft(data[i+1:], " \t")) {
			other = true
			continue
		}
		width := 0
		switch data[i+1] {
		case 'x':
			width = 2
		case 'u':
			width = 4
		case 'U':
			width = 8
		case 'n', 'r', 'N', 'L', 'P':
			// checking if an escaped backslash comes before this line break escape, if so a string parsed again holds a backslash before a break
			if i >= 2 && data[i-1] == '\\' && data[i-2] == '\\' {
				other = true
			}
		}
		if width == 0 || i+2+width > len(data) {
			continue
		}
		r, err := strconv.ParseUint(string(data[i+2:i+2+width]), 16, 32)
		if err != nil {
			continue
		}
		switch c := rune(r); {
		case breakRune(c):
			if i >= 2 && data[i-1] == '\\' && data[i-2] == '\\' {
				other = true
			}
		case c == '&':
			amp = true
		case c == '*':
			star = true
		case c == '\\' || c == 'x' || c == 'u' || c == 'U' || c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F':
			other = true
		}
	}
	return amp, star, other
}

// lineBreak tells if data starts with a line break as yaml.v3 reads one, a carriage return, a line feed, or U+0085, U+2028 or U+2029 in utf-8
func lineBreak(data []byte) bool {
	r, _ := utf8.DecodeRune(data)
	return len(data) > 0 && breakRune(r)
}

// breakRune tells if r is a line break as yaml.v3 reads one, see lineBreak
func breakRune(r rune) bool {
	return r == '\r' || r == '\n' || r == 0x85 || r == 0x2028 || r == 0x2029
}

// views gives back data as utf-8 each way a parser could decode it, data itself, and when it starts with a utf-16 or utf-32 byte order mark or holds a zero byte, data decoded as utf-16 and utf-32 in both byte orders
// yaml.v3 decodes utf-16 that starts with a byte order mark, and a zero byte is part of every utf-16 or utf-32 file of ascii text, so a file in either is checked as the parser sees it, not by its bytes, where a name's bytes in utf-16 differ by what follows them
// a guess that doesnt fit only costs a parse, so each order is tried rather than guessed at
func views(data []byte) [][]byte {
	vs := [][]byte{data}
	if !bytes.HasPrefix(data, []byte{0xfe, 0xff}) && !bytes.HasPrefix(data, []byte{0xff, 0xfe}) && bytes.IndexByte(data, 0) < 0 {
		return vs
	}
	// invoking decodeUnits for each width and byte order, its defined below
	for _, w := range []int{2, 4} {
		for _, big := range []bool{false, true} {
			vs = append(vs, decodeUnits(data, w, big))
		}
	}
	return vs
}

// decodeUnits decodes data as utf-16, when width is 2, or utf-32, when its 4, in big-endian order when big is set, into utf-8, a byte order mark and a unit that doesnt decode each as U+FFFD
func decodeUnits(data []byte, width int, big bool) []byte {
	out := make([]byte, 0, len(data))
	unit := func(i int) uint32 {
		var u uint32
		for k := range width {
			b := uint32(data[i+k])
			if big {
				u = u<<8 | b
			} else {
				u |= b << (8 * k)
			}
		}
		return u
	}
	for i := 0; i+width <= len(data); i += width {
		r := rune(unit(i))
		// checking if its the first half of a utf-16 surrogate pair, if so its joined with the second
		if width == 2 && utf16.IsSurrogate(r) && i+2*width <= len(data) {
			if d := utf16.DecodeRune(r, rune(unit(i+width))); d != utf8.RuneError {
				r = d
				i += width
			}
		}
		out = utf8.AppendRune(out, r)
	}
	return out
}

// tokens calls found with the name after each ind in data that follows a byte a node can start after, or any byte when anywhere is set, and gives back true once found does
func tokens(data []byte, ind byte, anywhere bool, found func(name string) bool) bool {
	for i := 0; i < len(data); {
		j := bytes.IndexByte(data[i:], ind)
		if j < 0 {
			return false
		}
		j += i
		i = j + 1
		// checking the byte before, a byte past 0x7f covers a byte order mark and the unicode line breaks U+0085, U+2028 and U+2029, and a zero byte one of a wider encoding
		if !anywhere && j > 0 && strings.IndexByte(" \t\r\n[{,:\x00", data[j-1]) < 0 && data[j-1] < 0x80 {
			continue
		}
		end := i
		for end < len(data) && nameByte(data[end]) {
			end++
		}
		if end > i && found(string(data[i:end])) {
			return true
		}
	}
	return false
}

// nameByte tells if b can follow & or * in an anchor's name, as yaml.v3's is_alpha has it, so a byte past 0x7f, like those of U+0085, U+2028 and U+2029, ends a name, and so does a zero byte, as views decodes a wider encoding
func nameByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b == '_' || b == '-'
}

// streamDocs parses data as yaml.v3's decoder reads a stream, each document until the end or one that doesnt parse, and tells if it parsed to the end
// a document with no alias adds nothing, so its kept only when every is set, for the strings in it, and a file of many empty documents isnt held in memory
func streamDocs(data []byte, every bool) (docs []*yaml.Node, whole bool) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var n yaml.Node
		// checking if it ended or failed, either way the documents parsed so far are counted
		if err := dec.Decode(&n); err != nil {
			return docs, errors.Is(err, io.EOF)
		}
		// invoking hasAlias, its defined below
		if every || hasAlias(&n) {
			docs = append(docs, &n)
		}
	}
}

// hasAlias tells if a document holds an alias, without following it
func hasAlias(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode {
		return true
	}
	for _, child := range n.Content {
		if hasAlias(child) {
			return true
		}
	}
	return false
}

// kyamlDocs parses data as kyaml's ByteReader does, with \r\n made \n, split on its separator, and the first document of each part decoded
// it gives back a parseError when a part with an anchor and an alias doesnt parse, so a parser that differs never gets past the check, with the line in data where it stopped
// a part with no anchor and alias adds nothing, so its parsed only when every is set, for the strings in it, and a file of many separators costs a scan rather than a parse per part
// each part is a slice of the data, ending at the \n its separator starts with, so the file is copied only to change its line ends
func kyamlDocs(data []byte, every bool) ([]*yaml.Node, error) {
	s := data
	if bytes.IndexByte(s, '\r') >= 0 {
		s = bytes.ReplaceAll(s, []byte("\r\n"), []byte("\n"))
	}
	var docs []*yaml.Node
	// lines counts the lines before the part, so a parse error names its line in the whole file
	lines, prev := 0, 0
	// parse decodes one part, its defined here so the parts are found and decoded in one pass
	parse := func(p []byte) error {
		// checking if it could hold an alias naming its own anchor, anchors dont reach across documents, if not it adds nothing and is parsed only for every
		// invoking mayAlias, its defined above
		aliases := mayAlias(p)
		if !aliases && !every {
			return nil
		}
		var n yaml.Node
		err := yaml.NewDecoder(bytes.NewReader(p)).Decode(&n)
		// checking if it parsed, one with no anchor and alias that didnt is skipped, one with them is a parseError, since its aliases cant be counted
		if err != nil {
			if !aliases || errors.Is(err, io.EOF) {
				return nil
			}
			// invoking yamlLine to find the line the parser stopped at, its defined in files.go
			line := 0
			if m := yamlLine.FindStringSubmatch(err.Error()); m != nil {
				line, _ = strconv.Atoi(m[1])
				line += lines
			}
			return &parseError{line: line}
		}
		docs = append(docs, &n)
		return nil
	}
	// splitting on each separator, kyaml refuses the whole stream when a separator line holds anything but a comment
	// sigs.k8s.io/yaml still reads the first document of such a stream, and expands its aliases, so one holding an anchor and an alias is a parseError, at the separator's line, since what they add isnt counted
	for pos := 0; ; {
		loc := kyamlSeparator.FindIndex(s[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		if rest := bytes.TrimSpace(s[start+4 : end]); len(rest) > 0 && rest[0] != '#' {
			// invoking mayAlias, its defined above
			if mayAlias(s) {
				return nil, &parseError{line: lines + bytes.Count(s[prev:start+1], []byte("\n")) + 1}
			}
			return nil, nil
		}
		if err := parse(s[prev : start+1]); err != nil {
			return nil, err
		}
		lines += bytes.Count(s[prev:end], []byte("\n"))
		prev, pos = end, end
	}
	if err := parse(s[prev:]); err != nil {
		return nil, err
	}
	return docs, nil
}

// added gives back what documents add once expanded, past what is written, and if thats past maxAliasNodes or maxAliasBytes, counting stops once it is
func added(docs []*yaml.Node) (Added, bool) {
	var written Added
	// counting the nodes and string bytes written, an alias as one node and no bytes
	for _, d := range docs {
		written = written.Plus(writtenSize(d))
	}
	limit := Added{Nodes: written.Nodes + maxAliasNodes, Bytes: written.Bytes + maxAliasBytes}
	c := &expansion{limit: limit, sizes: map[*yaml.Node]Added{}, open: map[*yaml.Node]bool{}}
	var total Added
	// counting each document's expanded nodes and bytes, stopping once past either limit
	for _, d := range docs {
		total = total.Plus(c.size(d))
		if total.past(limit) {
			return Added{Nodes: total.Nodes - written.Nodes, Bytes: total.Bytes - written.Bytes}, true
		}
	}
	return Added{Nodes: total.Nodes - written.Nodes, Bytes: total.Bytes - written.Bytes}, false
}

// Plus gives back a and b added
func (a Added) Plus(b Added) Added {
	return Added{Nodes: a.Nodes + b.Nodes, Bytes: a.Bytes + b.Bytes}
}

// past tells if a is past limit in nodes or bytes
func (a Added) past(limit Added) bool {
	return a.Nodes > limit.Nodes || a.Bytes > limit.Bytes
}

// writtenSize counts the nodes and string bytes written in a document, an alias as one node and no bytes, without following it
func writtenSize(n *yaml.Node) Added {
	s := Added{Nodes: 1}
	if n.Kind == yaml.ScalarNode {
		s.Bytes = int64(len(n.Value))
	}
	for _, child := range n.Content {
		s = s.Plus(writtenSize(child))
	}
	return s
}

// expansion counts a document's nodes and string bytes with each alias replaced by the node it names, sizes memoizes each anchored node's, so each alias costs its anchor's scalars' bytes without walking them again
type expansion struct {
	limit Added
	sizes map[*yaml.Node]Added
	// open holds the nodes being counted, so an alias inside the node it names counts as past the limit rather than recursing forever
	open map[*yaml.Node]bool
}

// over is a size past the limit, what a node counts as once its past it
func (c *expansion) over() Added {
	return Added{Nodes: c.limit.Nodes + 1, Bytes: c.limit.Bytes + 1}
}

// size gives back the expanded nodes and string bytes of n, at most just past the limit
func (c *expansion) size(n *yaml.Node) Added {
	// checking if its an alias, if so it counts as the node it names
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return Added{Nodes: 1}
		}
		return c.size(n.Alias)
	}
	// checking if its anchored, only an anchored node can be named by an alias, so only its count is kept, and the maps stay as small as the anchors
	anchored := n.Anchor != ""
	if anchored {
		// checking if its counted already, each node is counted once however many aliases name it
		if s, ok := c.sizes[n]; ok {
			return s
		}
		// checking if its being counted, an alias inside its own anchor, which expands without end
		if c.open[n] {
			return c.over()
		}
		c.open[n] = true
	}
	s := Added{Nodes: 1}
	if n.Kind == yaml.ScalarNode {
		s.Bytes = int64(len(n.Value))
	}
	// adding each child, stopping once past the limit
	for _, child := range n.Content {
		s = s.Plus(c.size(child))
		if s.past(c.limit) {
			s = c.over()
			break
		}
	}
	if anchored {
		delete(c.open, n)
		c.sizes[n] = s
	}
	return s
}

// checked holds each string already checked, with how many strings deep, and what it adds, so a string named by many aliases, or seen by both parses of the string around it, is parsed once
type checked map[checkedString]checkResult

// checkedString is a string checked, how many strings deep, and if its own nodes were counted, see ownAdds
type checkedString struct {
	s     string
	depth int
	own   bool
}

// checkResult is what a string checked adds once kustomize parses it, its own aliases and those of the strings in it, the nodes and bytes it parses to as written when they were counted, and if any is past the budget
type checkResult struct {
	added Added
	own   Added
	over  bool
}

// valueAdds gives back what the strings in a decoded value add once kustomize parses them as yaml, depth strings deep, each time one appears, and tells if any string holds yaml whose aliases expand past the budget
// kustomize parses strings as yaml, a patches entry's patch, an inline patchesStrategicMerge entry, a patchesJson6902 patch, an inline plugin config and a PatchTransformer's patch in it, so each string is checked as it decodes, escapes and all
// the value is decoded with its aliases expanded, so a string appears once for each alias naming it, and kustomize parses it each time, so its counted each time, while seen keeps it to one parse here
// this counts what aliases add, see ParsedAdds for the nodes the strings kustomize parses are written with
// counting stops once a string is over
func valueAdds(v any, depth int, seen checked) (Added, bool) {
	var total Added
	switch t := v.(type) {
	case string:
		// invoking stringAdds to check it, its defined below
		return stringAdds(t, depth, seen)
	case map[string]any:
		for _, x := range t {
			a, over := valueAdds(x, depth, seen)
			total = total.Plus(a)
			if over {
				return total, true
			}
		}
	case []any:
		for _, x := range t {
			a, over := valueAdds(x, depth, seen)
			total = total.Plus(a)
			if over {
				return total, true
			}
		}
	}
	return total, false
}

// stringAdds gives back what s adds once kustomize parses it as yaml, its own aliases and, depth strings deep, those of the strings in it, and tells if s or a string in it holds yaml whose aliases expand past the budget
// s is parsed for its strings only when one could hold an anchor and an alias, see mayHide
// a string already in seen at the same depth gives back what it gave the first time, without parsing it again
func stringAdds(s string, depth int, seen checked) (Added, bool) {
	// invoking checkString, its defined below
	r := checkString(s, depth, false, seen)
	return r.added, r.over
}

// ownAdds gives back what s adds once kustomize parses it as yaml, as stringAdds does, and also the nodes and bytes it parses to as written, but for a lone scalar, which the file around it counts already
// such a string is one node in the file, however much yaml it holds, but kustomize parses it each time it appears, an alias naming it or the map around it included, so a patch of 30,000 nodes named by 1,000 aliases is 30 million nodes there and here
// its only for a string kustomize parses, see parsedStrings and parsedKeys, since a large string it never parses, like an annotation, would cost a parse here alone
func ownAdds(s string, depth int, seen checked) (Added, bool) {
	// invoking checkString, its defined below
	r := checkString(s, depth, true, seen)
	return r.added.Plus(r.own), r.over
}

// parsedAdds gives back the nodes and bytes the strings in a Kustomization's field key are written with, each time one appears, for a field whose strings kustomize parses as yaml, and tells if any is over the budget
// valueAdds counts what their aliases add, this counts the rest, so a patch named by many aliases costs what kustomize parses for each, see ownAdds
func parsedAdds(key string, v any, depth int, seen checked) (Added, bool) {
	var total Added
	// invoking parsedStrings for the strings kustomize parses in the field, its defined below
	for _, e := range parsedStrings(key, v) {
		r := checkString(e, depth, true, seen)
		total = total.Plus(r.own)
		if r.over || total.past(Added{Nodes: MaxBuildAliasNodes, Bytes: MaxBuildAliasBytes}) {
			return total, true
		}
	}
	return total, false
}

// parsedStrings gives back each string kustomize parses as yaml in a Kustomization's field key, once for each time it appears in v, decoded with its aliases expanded
// a patchesStrategicMerge entry and an inline generators, transformers or validators entry is one, and so is a patches or patchesJson6902 entry's patch, a string that names a file is a lone scalar, so it adds nothing
// invoking isField so a key kustomize decodes as the field whatever its case counts too, its defined in files.go
func parsedStrings(key string, v any) []string {
	items, _ := v.([]any)
	var out []string
	switch {
	case isField(key, "patchesStrategicMerge") || isAnyField(key, map[string]bool{"generators": true, "transformers": true, "validators": true}):
		for _, e := range items {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	case isField(key, "patches") || isField(key, "patchesJson6902"):
		for _, e := range items {
			m, _ := e.(map[string]any)
			for k, x := range m {
				if s, ok := x.(string); ok && isField(k, "patch") {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// parsedKeys are the keys of a builtin plugin config whose strings kustomize parses as yaml, a PatchTransformer's patch, a PatchStrategicMergeTransformer's patches and a PatchJson6902Transformer's jsonOp
var parsedKeys = map[string]bool{"patch": true, "patches": true, "jsonOp": true}

// checkString checks s as stringAdds and ownAdds have it, counting the nodes and bytes it parses to as written only when own is set
func checkString(s string, depth int, own bool, seen checked) checkResult {
	key := checkedString{s, depth, own}
	if r, ok := seen[key]; ok {
		return r
	}
	data := []byte(s)
	// invoking aliasesAdd to check s itself, its defined above, one that doesnt parse counts as over
	a, err := aliasesAdd(data)
	if err != nil {
		r := checkResult{added: a, over: true}
		seen[key] = r
		return r
	}
	// invoking mayHide, its defined above
	hide := depth > 0 && mayHide(data)
	if !hide && !own {
		r := checkResult{added: a}
		seen[key] = r
		return r
	}
	// invoking streamDocs and kyamlDocs to parse it the ways kustomize can, ownSize to count its nodes as written, and scalarsAdds to check each string in it, theyre defined above and below
	// kustomize parses it one way or the other, so the larger of the two counts, and only one parse is in memory at a time
	var n, w Added
	over := false
	docs, _ := streamDocs(data, true)
	if own {
		w = ownSize(docs)
	}
	if hide {
		n, over = scalarsAdds(docs, depth-1, seen)
	}
	docs = nil
	if !over {
		chunks, _ := kyamlDocs(data, true)
		if own {
			w = w.Max(ownSize(chunks))
		}
		if hide {
			var m Added
			m, over = scalarsAdds(chunks, depth-1, seen)
			n = n.Max(m)
		}
	}
	r := checkResult{added: a.Plus(n), own: w, over: over}
	seen[key] = r
	return r
}

// ownSize counts the nodes and string bytes written in documents, as writtenSize does, leaving out a document that holds only a scalar, since a string that parses to one is the node the file counts already
func ownSize(docs []*yaml.Node) Added {
	var total Added
	for _, d := range docs {
		if len(d.Content) == 1 && d.Content[0].Kind == yaml.ScalarNode {
			continue
		}
		// invoking writtenSize, its defined above
		total = total.Plus(writtenSize(d))
	}
	return total
}

// Max gives back the larger of a and b in nodes and in bytes, each on its own
func (a Added) Max(b Added) Added {
	return Added{Nodes: max(a.Nodes, b.Nodes), Bytes: max(a.Bytes, b.Bytes)}
}

// scalarsAdds gives back what the scalars in documents add once kustomize parses them as yaml, depth strings deep, each alias counted as the node it names, and tells if any is over or the total passes the build's budget
// kustomize decodes a document with its aliases expanded and then parses each string in it, a PatchTransformer's patch in a List of them, so a string named by many aliases is parsed once per alias there
// each anchored node's total is memoized, as expansion.size has it, so each string is parsed once here and each alias costs no more than a lookup
func scalarsAdds(docs []*yaml.Node, depth int, seen checked) (Added, bool) {
	limit := Added{Nodes: MaxBuildAliasNodes, Bytes: MaxBuildAliasBytes}
	// sizes is keyed by the node and if its a value kustomize parses, see parsedKeys, since a scalar named by aliases under two keys counts its own nodes under one only
	type sized struct {
		n      *yaml.Node
		parsed bool
	}
	sizes := map[sized]Added{}
	// open holds the anchored nodes being counted, so an alias inside the node it names counts as over rather than recursing forever
	open := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node, parsed bool) (Added, bool)
	walk = func(n *yaml.Node, parsed bool) (Added, bool) {
		if n == nil {
			return Added{}, false
		}
		// checking if its an alias, if so it counts as the node it names
		if n.Kind == yaml.AliasNode {
			return walk(n.Alias, parsed)
		}
		anchored := n.Anchor != ""
		if anchored {
			if a, ok := sizes[sized{n, parsed}]; ok {
				return a, false
			}
			if open[n] {
				return Added{}, true
			}
			open[n] = true
		}
		var total Added
		over := false
		if n.Kind == yaml.ScalarNode {
			// invoking scalarValue for the string it decodes to, and stringAdds or ownAdds to parse it, theyre defined below and above
			// ownAdds counts the nodes it parses to as well, for a value kustomize parses, since kustomize parses a PatchTransformer's patch each time the config around it names it
			if parsed {
				total, over = ownAdds(scalarValue(n), depth, seen)
			} else {
				total, over = stringAdds(scalarValue(n), depth, seen)
			}
		}
		for i, child := range n.Content {
			if over {
				break
			}
			// checking if its a mapping's value under a key kustomize parses, invoking isAnyField so a key in any case counts, its defined in files.go
			p := n.Kind == yaml.MappingNode && i%2 == 1 && isAnyField(n.Content[i-1].Value, parsedKeys)
			var a Added
			a, over = walk(child, p)
			total = total.Plus(a)
			over = over || total.past(limit)
		}
		if anchored {
			delete(open, n)
			sizes[sized{n, parsed}] = total
		}
		return total, over
	}
	var total Added
	for _, d := range docs {
		a, over := walk(d, false)
		total = total.Plus(a)
		if over || total.past(limit) {
			return total, true
		}
	}
	return total, false
}

// scalarValue gives back the string a scalar decodes to, its text, but for a !!binary one, which yaml decodes from base64, so yaml hidden in one is checked as kustomize decodes it
// ShortTag gives the tag as the parser resolved it, so a %TAG handle, a verbatim !<tag:yaml.org,2002:binary> and a uri-escaped one all count, and one whose base64 doesnt decode is checked as written
func scalarValue(n *yaml.Node) string {
	if n.ShortTag() != "!!binary" {
		return n.Value
	}
	var s string
	if err := n.Decode(&s); err != nil {
		return n.Value
	}
	return s
}

// FileAdds takes a file's path and contents, a file kustomize reads, and gives back what its aliases add once expanded, and what the aliases in each string in it add once kustomize parses that string
// a replacement whose target's field path runs into a string, like a ConfigMap's data.cfg holding json, parses that string with yaml.v3 and marshals it back, so an anchored string named by many aliases in it is copied once per alias, see setValueInStructuredData in sigs.k8s.io/kustomize/api/filters/replacement
// it gives back an AliasError when either is past the budget, or a SyntaxError when a part holding anchors and aliases doesnt parse, since sigs.k8s.io/yaml reads only the first node of a patch that yaml.v3 refuses, and expands its aliases there, see jsonPatchFromBytes in sigs.k8s.io/kustomize/api/internal/builtins
func FileAdds(path string, data []byte) (Added, error) {
	// invoking AliasesAdd for the file's own aliases, its defined above
	a, err := AliasesAdd(path, data)
	if err != nil {
		return a, err
	}
	// invoking StringsAdd, its defined below
	s, err := StringsAdd(path, data)
	return a.Plus(s), err
}

// DataAdds takes a file's path and a value a configMapGenerator or secretGenerator makes, a literal's value or a files entry's contents, and gives back what its aliases add once a replacement parses it, and an AliasError when thats past the budget
// kustomize copies the value into the ConfigMap or Secret as one string, and a replacement whose field path runs into it parses it with yaml.v3 and marshals it back, so it counts as a resource's string does, see StringsAdd
// a value that doesnt parse adds what the documents before it add, since the replacement leaves it as it is, so plain data, a script or a config holding & and *, is never refused for it
func DataAdds(path string, data []byte) (Added, error) {
	// invoking aliasesAdd, its defined above, a parseError keeps what the documents before it add
	a, err := aliasesAdd(data)
	var perr *parseError
	if err != nil && !errors.As(err, &perr) {
		return a, &AliasError{Path: path}
	}
	return a, nil
}

// EnvAdds takes a file's path and contents, a file a configMapGenerator or secretGenerator names in envs, and gives back what the aliases in each value in it add, as DataAdds has it, and an AliasError when thats past the budget
// kustomize reads it a line at a time, each key=value line a value of its own, see keyValuesFromLines in sigs.k8s.io/kustomize/api/kv, so each value is counted on its own and their totals added
// its read as kustomize reads it, with a bufio.Scanner, so a line kustomize skips, blank or a comment once its leading space is trimmed, is skipped, and the count stops where kustomize stops, at a line past the scanner's 64 KiB
func EnvAdds(path string, data []byte) (Added, error) {
	limit := Added{Nodes: MaxBuildAliasNodes, Bytes: MaxBuildAliasBytes}
	var total Added
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for first := true; scanner.Scan(); first = false {
		line := scanner.Bytes()
		// trimming a byte order mark from the first line and leading space from each, as kustomize does
		if first {
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
		}
		line = bytes.TrimLeftFunc(line, unicode.IsSpace)
		// checking if its blank or a comment, if so kustomize skips it
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		_, value, ok := bytes.Cut(line, []byte("="))
		if !ok {
			continue
		}
		// invoking DataAdds, its defined above
		a, err := DataAdds(path, value)
		total = total.Plus(a)
		if err != nil {
			return total, err
		}
		if total.past(limit) {
			return total, &AliasError{Path: path}
		}
	}
	return total, nil
}

// StringsAdd takes a file's path and contents, and gives back what the aliases in each string in it add once kustomize parses that string, the part of FileAdds past the file's own aliases, and an AliasError when thats past the budget
func StringsAdd(path string, data []byte) (Added, error) {
	// invoking stringsAdd, its defined below
	s, over := stringsAdd(data)
	if over {
		return s, &AliasError{Path: path}
	}
	return s, nil
}

// FileReason takes the error FileAdds gave back, and gives back why a Kustomization that can read the file is refused, naming only the file, as shown
func FileReason(err error, shown string) string {
	var serr *SyntaxError
	if errors.As(err, &serr) {
		return shown + " holds yaml anchors and aliases and doesn't parse, so what they add can't be counted"
	}
	// invoking AliasFileReason, its defined above
	return AliasFileReason(shown)
}

// stringsAdd gives back what the aliases in each string in yaml documents add once each string is parsed as yaml.v3 parses it, each time the string appears, an alias naming it included, and tells if one is past the budget or all are past the build's
// a string is only parsed when it could hold an alias naming an anchor it holds, see mayAlias, and the documents only when one could, see mayHide, so a file of plain strings costs a scan
// a string that doesnt parse adds only what its documents that parse add, since kustomize parses a target's string with yaml.v3 and leaves it as it is when that fails
func stringsAdd(data []byte) (Added, bool) {
	// invoking mayHide, its defined above
	if !mayHide(data) {
		return Added{}, false
	}
	// invoking streamDocs and kyamlDocs to parse it the ways kustomize can, theyre defined above, the larger of the two counts and only one parse is in memory at a time
	docs, _ := streamDocs(data, true)
	n, over := scalarAliasesAdd(docs)
	docs = nil
	if over {
		return n, true
	}
	chunks, _ := kyamlDocs(data, true)
	m, over := scalarAliasesAdd(chunks)
	return n.Max(m), over
}

// scalarAliasesAdd gives back what the aliases in the scalars of documents add once each scalar is parsed as yaml, each alias to a scalar or the node around it counted as the node it names, and tells if one is past the budget or all are past the build's
// each anchored node's total is memoized and each string's count is kept, so each string is parsed once and each alias costs a lookup
func scalarAliasesAdd(docs []*yaml.Node) (Added, bool) {
	limit := Added{Nodes: MaxBuildAliasNodes, Bytes: MaxBuildAliasBytes}
	sizes := map[*yaml.Node]Added{}
	// stringCount is what a string's aliases add and if thats past the budget
	type stringCount struct {
		added Added
		over  bool
	}
	strs := map[string]stringCount{}
	open := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node) (Added, bool)
	walk = func(n *yaml.Node) (Added, bool) {
		if n == nil {
			return Added{}, false
		}
		if n.Kind == yaml.AliasNode {
			return walk(n.Alias)
		}
		anchored := n.Anchor != ""
		if anchored {
			if a, ok := sizes[n]; ok {
				return a, false
			}
			if open[n] {
				return Added{}, true
			}
			open[n] = true
		}
		var total Added
		over := false
		if n.Kind == yaml.ScalarNode {
			// checking if its counted already, if not its parsed now, kustomize parses the scalar's value as written, so a !!binary one is parsed as its base64
			r, ok := strs[n.Value]
			if !ok {
				// invoking aliasesAdd, its defined above, a parseError keeps what the documents before it add
				a, err := aliasesAdd([]byte(n.Value))
				var perr *parseError
				r = stringCount{a, err != nil && !errors.As(err, &perr)}
				strs[n.Value] = r
			}
			total, over = r.added, r.over
		}
		for _, child := range n.Content {
			if over {
				break
			}
			var a Added
			a, over = walk(child)
			total = total.Plus(a)
			over = over || total.past(limit)
		}
		if anchored {
			delete(open, n)
			sizes[n] = total
		}
		return total, over
	}
	var total Added
	for _, d := range docs {
		a, over := walk(d)
		total = total.Plus(a)
		if over || total.past(limit) {
			return total, true
		}
	}
	return total, false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
