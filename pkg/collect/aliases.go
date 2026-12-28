// refuses a yaml file whose aliases expand past a budget, before anything decodes it, so a file of nested aliases cant grow a read to gigabytes of memory
// sigs.k8s.io/yaml already refuses one, with its excessive aliasing check, but kustomize's kyaml decodes plugin configs and patches without that check, so kbuild runs this on every file it hands kustomize

package collect

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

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
// anything in quotes or comments counts too, and a zero byte counts as a name byte or a space, so utf-16 and utf-32 files are covered, which only costs a parse
func mayAlias(data []byte) bool {
	anchors := map[string]bool{}
	// invoking tokens to collect each anchor's name, then to find an alias naming one, its defined below
	tokens(data, '&', false, func(name string) bool { anchors[name] = true; return false })
	return len(anchors) > 0 && tokens(data, '*', false, func(name string) bool { return anchors[name] })
}

// mayHide tells if a string in data, once data is parsed as yaml, could hold an alias naming an anchor it holds, without parsing data
// such a string is written in data as it decodes, but for where it starts, so a * and a & before the same name count after any byte, and for escapes, which only a double-quoted string has, so a backslash counts only with a double quote
// a tag counts too, since a !!binary string decodes from base64 into any bytes, so a ! anywhere counts, a %TAG handle or a verbatim tag included
// a string with none of these, like an annotation holding a backslash, is never parsed for its strings, so its check costs a scan
func mayHide(data []byte) bool {
	if bytes.IndexByte(data, '\\') >= 0 && bytes.IndexByte(data, '"') >= 0 || bytes.IndexByte(data, '!') >= 0 {
		return true
	}
	anchors := map[string]bool{}
	// invoking tokens to collect each anchor's name, then to find an alias naming one, its defined above
	tokens(data, '&', true, func(name string) bool { anchors[name] = true; return false })
	return len(anchors) > 0 && tokens(data, '*', true, func(name string) bool { return anchors[name] })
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
		// checking the byte before, a byte past 0x7f covers a byte order mark and unicode line breaks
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

// nameByte tells if b can follow & or * in an anchor's name, as yaml.v3's is_alpha has it, or is a zero byte of a wider encoding
func nameByte(b byte) bool {
	return b >= '0' && b <= '9' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b == '_' || b == '-' || b == 0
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
	for pos := 0; ; {
		loc := kyamlSeparator.FindIndex(s[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		if rest := bytes.TrimSpace(s[start+4 : end]); len(rest) > 0 && rest[0] != '#' {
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

// checkedString is a string checked and how many strings deep
type checkedString struct {
	s     string
	depth int
}

// checkResult is what a string checked adds once kustomize parses it, its own aliases and those of the strings in it, and if any is past the budget
type checkResult struct {
	added Added
	over  bool
}

// valueAdds gives back what the strings in a decoded value add once kustomize parses them as yaml, depth strings deep, each time one appears, and tells if any string holds yaml whose aliases expand past the budget
// kustomize parses strings as yaml, a patches entry's patch, an inline patchesStrategicMerge entry, a patchesJson6902 patch, an inline plugin config and a PatchTransformer's patch in it, so each string is checked as it decodes, escapes and all
// the value is decoded with its aliases expanded, so a string appears once for each alias naming it, and kustomize parses it each time, so its counted each time, while seen keeps it to one parse here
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
	key := checkedString{s, depth}
	if r, ok := seen[key]; ok {
		return r.added, r.over
	}
	// invoking aliasesAdd to check s itself, its defined above, one that doesnt parse counts as over
	a, err := aliasesAdd([]byte(s))
	if err != nil {
		seen[key] = checkResult{added: a, over: true}
		return a, true
	}
	// invoking mayHide, its defined above
	if depth == 0 || !mayHide([]byte(s)) {
		seen[key] = checkResult{added: a}
		return a, false
	}
	// invoking streamDocs and kyamlDocs to parse it the ways kustomize can, and scalarsAdds to check each string in it, theyre defined above and below
	// kustomize parses it one way or the other, so the larger of the two counts
	docs, _ := streamDocs([]byte(s), true)
	n, over := scalarsAdds(docs, depth-1, seen)
	if !over {
		chunks, _ := kyamlDocs([]byte(s), true)
		var m Added
		m, over = scalarsAdds(chunks, depth-1, seen)
		n = Added{Nodes: max(n.Nodes, m.Nodes), Bytes: max(n.Bytes, m.Bytes)}
	}
	r := checkResult{added: a.Plus(n), over: over}
	seen[key] = r
	return r.added, r.over
}

// scalarsAdds gives back what the scalars in documents add once kustomize parses them as yaml, depth strings deep, each alias counted as the node it names, and tells if any is over or the total passes the build's budget
// kustomize decodes a document with its aliases expanded and then parses each string in it, a PatchTransformer's patch in a List of them, so a string named by many aliases is parsed once per alias there
// each anchored node's total is memoized, as expansion.size has it, so each string is parsed once here and each alias costs no more than a lookup
func scalarsAdds(docs []*yaml.Node, depth int, seen checked) (Added, bool) {
	limit := Added{Nodes: MaxBuildAliasNodes, Bytes: MaxBuildAliasBytes}
	sizes := map[*yaml.Node]Added{}
	// open holds the anchored nodes being counted, so an alias inside the node it names counts as over rather than recursing forever
	open := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node) (Added, bool)
	walk = func(n *yaml.Node) (Added, bool) {
		if n == nil {
			return Added{}, false
		}
		// checking if its an alias, if so it counts as the node it names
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
			// invoking scalarValue for the string it decodes to, and stringAdds to parse it, theyre defined below and above
			total, over = stringAdds(scalarValue(n), depth, seen)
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
