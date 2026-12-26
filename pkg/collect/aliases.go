// refuses a yaml file whose aliases expand past a fixed budget, before anything decodes it, so a file of nested aliases cant grow a read to gigabytes of memory
// sigs.k8s.io/yaml already refuses one, with its excessive aliasing check, but kustomize's kyaml decodes plugin configs and patches without that check, so kbuild runs this on every file it hands kustomize

package collect

import (
	"bytes"
	"fmt"

	yaml "go.yaml.in/yaml/v3"
)

// maxAliasNodes caps the nodes aliases can add to a file once expanded, past the nodes written in it
// a file well past any real manifest's use of anchors, like <<: *defaults, still decodes in a few hundred megabytes at most
const maxAliasNodes = 1_000_000

// AliasError means a file's yaml aliases expand past maxAliasNodes, it names only the file, never what is in it
type AliasError struct {
	Path string
}

// Error builds the message
func (e *AliasError) Error() string {
	return fmt.Sprintf("%s: its yaml aliases expand past %d nodes, more than the read decodes", e.Path, maxAliasNodes)
}

// RefuseAliases takes a file's path and contents, and gives back an AliasError when its yaml aliases expand past maxAliasNodes
// a file that doesnt parse as yaml passes, since nothing decodes it into more than it holds
func RefuseAliases(path string, data []byte) error {
	// invoking aliasesOver to count the expanded nodes, its defined below
	if aliasesOver(data) {
		return &AliasError{Path: path}
	}
	return nil
}

// aliasesOver tells if yaml documents expand, once each alias is replaced by the node it names, to more than maxAliasNodes past the nodes written
// parsing into yaml.Node keeps each alias as one node pointing at its anchor, so the parse is as big as the file, and the count is memoized per node, so it is linear too
func aliasesOver(data []byte) bool {
	// checking if theres an alias indicator at all, a file with none cant expand, in utf-16 too since the byte is the same
	if !bytes.Contains(data, []byte("*")) {
		return false
	}
	var docs []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	// parsing each document until the end or one that doesnt parse
	for {
		var n yaml.Node
		// checking if it ended or failed, either way the documents parsed so far are counted
		if err := dec.Decode(&n); err != nil {
			break
		}
		docs = append(docs, &n)
	}
	written := 0
	// counting the nodes written, an alias as one
	for _, d := range docs {
		written += writtenNodes(d)
	}
	limit := int64(written) + maxAliasNodes
	c := &expansion{limit: limit, size: map[*yaml.Node]int64{}, open: map[*yaml.Node]bool{}}
	var total int64
	// counting each document's expanded nodes, stopping once past the limit
	for _, d := range docs {
		total += c.nodes(d)
		if total > limit {
			return true
		}
	}
	return false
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
