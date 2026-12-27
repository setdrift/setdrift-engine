// refuses a yaml file whose aliases expand past a budget, before anything decodes it, so a file of nested aliases cant grow a read to gigabytes of memory
// sigs.k8s.io/yaml already refuses one, with its excessive aliasing check, but kustomize's kyaml decodes plugin configs and patches without that check, so kbuild runs this on every file it hands kustomize

package collect

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"

	yaml "go.yaml.in/yaml/v3"
)

// maxAliasNodes is the most the aliases in a file can add to it once expanded, past the nodes written in it
// kustomize builds up to about 1.7 KB of heap for each node it decodes, so a million is about 1.7 GB at most
// kbuild caps a whole build at the same million, adding a file's nodes each time kustomize reads it, see MaxBuildAliasNodes, so no one file can pass that cap alone
const maxAliasNodes = 1_000_000

// MaxBuildAliasNodes is the most the aliases in every file a build reads can add, all reads counted, so files each just under maxAliasNodes, or one base read by many overlays, cant add up to gigabytes
const MaxBuildAliasNodes = maxAliasNodes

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
	return e.Path + ": its yaml aliases expand past" + aliasBudget
}

// aliasBudget ends a message about yaml refused for its aliases
const aliasBudget = " the nodes the read decodes"

// BuildAliasReason is why a build is refused when the files it reads, each read counted, hold aliases adding more than MaxBuildAliasNodes
const BuildAliasReason = "the files it reads, counted each time kustomize reads them, hold yaml aliases that expand past" + aliasBudget

// RefuseAliases takes a file's path and contents, and gives back an AliasError when its yaml aliases expand past the budget
// a file that doesnt parse as yaml passes, unless kyaml would read part of it and that part holds anchors and aliases
func RefuseAliases(path string, data []byte) error {
	_, err := AliasNodes(path, data)
	return err
}

// AliasNodes takes a file's path and contents, and gives back how many nodes its aliases add once expanded, past the nodes written, or an AliasError when thats past the budget
func AliasNodes(path string, data []byte) (int64, error) {
	// invoking aliasesAdd to count the expanded nodes, its defined below
	n, over := aliasesAdd(data)
	if over {
		return n, &AliasError{Path: path}
	}
	return n, nil
}

// aliasesOver tells if yaml documents expand, once each alias is replaced by the node it names, past the budget
func aliasesOver(data []byte) bool {
	// invoking aliasesAdd, its defined below
	_, over := aliasesAdd(data)
	return over
}

// aliasesAdd gives back how many nodes yaml documents add once each alias is replaced by the node it names, past the nodes written, and if thats past maxAliasNodes
// it counts the documents two ways, as yaml.v3 decodes a stream and as kyaml's ByteReader splits one, since a document end or bad line stops the first but not the second, and gives back the larger
// parsing into yaml.Node keeps each alias as one node pointing at its anchor, so the parse is as big as the file, and the count is memoized per node, so it is linear too
// the first parse is counted and dropped before the second is made, so only one is in memory at a time
func aliasesAdd(data []byte) (int64, bool) {
	// invoking mayAlias to skip a file with no anchor and alias at all, its defined below
	if !mayAlias(data) {
		return 0, false
	}
	// invoking streamDocs and kyamlDocs to parse the two ways, and added to count each, theyre defined below
	n, over := added(streamDocs(data))
	if over {
		return n, true
	}
	chunks, bad := kyamlDocs(data)
	if bad {
		return n, true
	}
	m, over := added(chunks)
	return max(n, m), over
}

// mayAlias tells if data holds an alias naming an anchor it holds, a * and a & each where a node starts and before the same name, without parsing it
// anything in quotes or comments counts too, and a zero byte counts as a name byte or a space, so utf-16 and utf-32 files are covered, which only costs a parse
func mayAlias(data []byte) bool {
	anchors := map[string]bool{}
	// invoking tokens to collect each anchor's name, then to find an alias naming one, its defined below
	tokens(data, '&', func(name string) bool { anchors[name] = true; return false })
	return len(anchors) > 0 && tokens(data, '*', func(name string) bool { return anchors[name] })
}

// tokens calls found with the name after each ind in data that follows a byte a node can start after, and gives back true once found does
func tokens(data []byte, ind byte, found func(name string) bool) bool {
	for i := 0; i < len(data); {
		j := bytes.IndexByte(data[i:], ind)
		if j < 0 {
			return false
		}
		j += i
		i = j + 1
		// checking the byte before, a byte past 0x7f covers a byte order mark and unicode line breaks
		if j > 0 && strings.IndexByte(" \t\r\n[{,:\x00", data[j-1]) < 0 && data[j-1] < 0x80 {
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

// streamDocs parses data as yaml.v3's decoder reads a stream, each document until the end or one that doesnt parse
func streamDocs(data []byte) []*yaml.Node {
	var docs []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	for {
		var n yaml.Node
		// checking if it ended or failed, either way the documents parsed so far are counted
		if err := dec.Decode(&n); err != nil {
			return docs
		}
		docs = append(docs, &n)
	}
}

// kyamlDocs parses data as kyaml's ByteReader does, with \r\n made \n, split on its separator, and the first document of each part decoded
// it gives back bad when a part with an anchor and an alias doesnt parse, so a parser that differs never gets past the check
func kyamlDocs(data []byte) (docs []*yaml.Node, bad bool) {
	s := strings.ReplaceAll(string(data), "\r\n", "\n")
	var parts []string
	prev := 0
	// splitting on each separator, kyaml refuses the whole stream when a separator line holds anything but a comment
	for _, loc := range kyamlSeparator.FindAllStringIndex(s, -1) {
		if rest := strings.TrimSpace(s[loc[0]+4 : loc[1]]); rest != "" && rest[0] != '#' {
			return nil, false
		}
		parts = append(parts, s[prev:loc[0]]+"\n")
		prev = loc[1]
	}
	parts = append(parts, s[prev:])
	for _, p := range parts {
		var n yaml.Node
		err := yaml.NewDecoder(strings.NewReader(p)).Decode(&n)
		// checking if it parsed, one that didnt counts as over when it holds an anchor and an alias
		if err != nil {
			if mayAlias([]byte(p)) && !errors.Is(err, io.EOF) {
				return nil, true
			}
			continue
		}
		docs = append(docs, &n)
	}
	return docs, false
}

// added gives back how many nodes documents add once expanded, past the nodes written, and if thats past maxAliasNodes, counting stops once it is
func added(docs []*yaml.Node) (int64, bool) {
	var written int64
	// counting the nodes written, an alias as one
	for _, d := range docs {
		written += int64(writtenNodes(d))
	}
	limit := written + maxAliasNodes
	c := &expansion{limit: limit, size: map[*yaml.Node]int64{}, open: map[*yaml.Node]bool{}}
	var total int64
	// counting each document's expanded nodes, stopping once past the limit
	for _, d := range docs {
		total += c.nodes(d)
		if total > limit {
			return total - written, true
		}
	}
	return total - written, false
}

// writtenNodes counts the nodes written in a document, an alias as one node, without following it
func writtenNodes(n *yaml.Node) int {
	count := 1
	for _, child := range n.Content {
		count += writtenNodes(child)
	}
	return count
}

// expansion counts a document's nodes with each alias replaced by the node it names, size memoizes each node's count, capped at limit+1
type expansion struct {
	limit int64
	size  map[*yaml.Node]int64
	// open holds the nodes being counted, so an alias inside the node it names counts as past the limit rather than recursing forever
	open map[*yaml.Node]bool
}

// nodes gives back the expanded count of n, at most limit+1
func (c *expansion) nodes(n *yaml.Node) int64 {
	// checking if its an alias, if so it counts as the node it names
	if n.Kind == yaml.AliasNode {
		if n.Alias == nil {
			return 1
		}
		return c.nodes(n.Alias)
	}
	// checking if its counted already, each node is counted once however many aliases name it
	if s, ok := c.size[n]; ok {
		return s
	}
	// checking if its being counted, an alias inside its own anchor, which expands without end
	if c.open[n] {
		return c.limit + 1
	}
	c.open[n] = true
	s := int64(1)
	// adding each child, stopping once past the limit
	for _, child := range n.Content {
		s += c.nodes(child)
		if s > c.limit {
			s = c.limit + 1
			break
		}
	}
	delete(c.open, n)
	c.size[n] = s
	return s
}

// checked holds each string already checked, with how many strings deep, so a string named by many aliases, or seen by both parses of the string around it, is parsed once
type checked map[checkedString]bool

// checkedString is a string checked and how many strings deep
type checkedString struct {
	s     string
	depth int
}

// valueOver tells if any string in a decoded value, at any depth, holds yaml whose aliases expand past the budget, or holds yaml with such a string, depth strings deep
// kustomize parses strings as yaml, a patches entry's patch, an inline patchesStrategicMerge entry, a patchesJson6902 patch, an inline plugin config and a PatchTransformer's patch in it, so each string is checked as it decodes, escapes and all
// the value is decoded with its aliases expanded, so seen skips a string checked already, one anchor named by many aliases is parsed once
func valueOver(v any, depth int, seen checked) bool {
	switch t := v.(type) {
	case string:
		// invoking stringOver to check it, its defined below
		return stringOver(t, depth, seen)
	case map[string]any:
		for _, x := range t {
			if valueOver(x, depth, seen) {
				return true
			}
		}
	case []any:
		for _, x := range t {
			if valueOver(x, depth, seen) {
				return true
			}
		}
	}
	return false
}

// stringOver tells if s holds yaml whose aliases expand past the budget, or, depth strings deep, a string that does
// a string in s can only hide an anchor or alias from the check of s behind an escape, so s is parsed for its strings only when it has an anchor and an alias or a backslash
// a string already in seen at the same depth passes, it was checked and passed
func stringOver(s string, depth int, seen checked) bool {
	key := checkedString{s, depth}
	if seen[key] {
		return false
	}
	seen[key] = true
	// invoking aliasesOver to check s itself, its defined above
	if aliasesOver([]byte(s)) {
		return true
	}
	if depth == 0 || !mayAlias([]byte(s)) && !strings.Contains(s, `\`) {
		return false
	}
	// invoking streamDocs and kyamlDocs to parse it the ways kustomize can, and scalarsOver to check each string in it, theyre defined above and below
	chunks, _ := kyamlDocs([]byte(s))
	return scalarsOver(append(streamDocs([]byte(s)), chunks...), depth-1, seen)
}

// scalarsOver tells if any scalar written in documents, each once without following aliases, holds yaml whose aliases expand past the budget, depth strings deep
func scalarsOver(docs []*yaml.Node, depth int, seen checked) bool {
	nodes := map[*yaml.Node]bool{}
	var walk func(n *yaml.Node) bool
	walk = func(n *yaml.Node) bool {
		if n == nil || n.Kind == yaml.AliasNode || nodes[n] {
			return false
		}
		nodes[n] = true
		if n.Kind == yaml.ScalarNode {
			return stringOver(n.Value, depth, seen)
		}
		for _, child := range n.Content {
			if walk(child) {
				return true
			}
		}
		return false
	}
	for _, d := range docs {
		if walk(d) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
