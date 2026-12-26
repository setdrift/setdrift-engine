// the snapshot scan command, it reads what an export wrote and lists each value this version's redactor would replace, by path and rule, never the value
// an export an older version wrote can hold a credential that version missed, this is how to find each one to rotate

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"
	yamlv3 "go.yaml.in/yaml/v3"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
	yamlv2 "sigs.k8s.io/yaml/goyaml.v2"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// scanHit is one value found, the file its in, the object, the path and the rule
type scanHit struct {
	file, object, path, why string
}

// newSnapshotScanCmd builds snapshot scan, it walks the files and directories given and lists the hits by rule
// it ends with exit status 1 when it finds any, so a script can stop on it
func newSnapshotScanCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "scan <path>...",
		Short: "List values in an export or snapshot that look like credentials, by path and rule, never the value",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var hits []scanHit
			files := 0
			// going through each path given, a directory is walked
			for _, root := range args {
				err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
					// checking if the entry couldnt be read, or is a directory
					if err != nil {
						return err
					}
					if d.IsDir() {
						return nil
					}
					// invoking scanFile to read the objects in the file and scan each, its defined below
					found, ok, err := scanFile(p)
					if err != nil {
						return fmt.Errorf("%s: %w", p, err)
					}
					// checking if it was a file scan reads
					if ok {
						files++
						hits = append(hits, found...)
					}
					return nil
				})
				if err != nil {
					return err
				}
			}
			// invoking writeScan to list the hits, its defined below
			writeScan(cmd.OutOrStdout(), hits)
			// checking if nothing was found
			if len(hits) == 0 {
				fmt.Fprintf(cmd.ErrOrStderr(), "%s scanned, no value looks like a credential\n", text.Plural(files, "file", "files"))
				return nil
			}
			fmt.Fprintf(cmd.ErrOrStderr(), "%s scanned, %s. %s in the files in clear: rotate it, then export again\n",
				text.Plural(files, "file", "files"), text.Plural(len(hits), "value looks like a credential", "values look like credentials"), text.Word(len(hits), "It is", "Each is"))
			return &exitError{code: 1}
		},
	}
}

// scanFile takes a file and gives back the hits in it, and false when its not a kind of file scan reads
// it reads manifests in YAML or JSON (.yaml, .yml, .json and the .redacted copies an export writes), and snapshots (.pb, .pb.zst and the readable .json)
func scanFile(p string) ([]scanHit, bool, error) {
	name := strings.TrimSuffix(p, ".redacted")
	ext := filepath.Ext(name)
	// checking if its a snapshot, a manifest, or neither
	switch {
	case strings.HasSuffix(name, ".pb") || strings.HasSuffix(name, ".pb.zst"):
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, false, err
		}
		// invoking snapshot.Parse to read the snapshot, its defined in pkg/snapshot/snapshot.go
		s, err := snapshot.Parse(b)
		if err != nil {
			return nil, false, err
		}
		var hits []scanHit
		// going through each resource's manifest
		for _, r := range s.GetResources() {
			var m map[string]any
			// checking if the manifest parses, one that doesnt is skipped
			if json.Unmarshal([]byte(r.GetManifestJson()), &m) != nil {
				continue
			}
			// invoking scanObject, its defined below
			hits = append(hits, scanObject(p, m)...)
		}
		return hits, true, nil
	case ext == ".yaml" || ext == ".yml" || ext == ".json":
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, false, err
		}
		// invoking documents to split the file into objects, its defined below
		docs, err := documents(b)
		// checking if the file doesnt parse, if so its an error, like a .pb that isnt a snapshot, not a clean file
		if err != nil {
			return nil, false, err
		}
		var hits []scanHit
		for _, m := range docs {
			hits = append(hits, scanObject(p, m)...)
		}
		return hits, true, nil
	}
	return nil, false, nil
}

// documents takes a file of YAML or JSON and gives back the objects in it, a list's items, and a readable snapshot's manifests
// it gives back an error when a document doesnt parse, like one with a duplicate key or a tab in its indentation, so its never counted as clean
// the error says the document and line only, as the parser's own text can quote a value
func documents(b []byte) ([]map[string]any, error) {
	var out []map[string]any
	// the yaml reader splits the file on the --- delimiter as export does, JSON is one document
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(b)))
	// reading one document at a time, n counts them for the error messages
	for n := 1; ; n++ {
		doc, err := reader.Read()
		// checking if the documents ran out, if so were done
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		// checking for any other error, its left out too, as a bad --- line is quoted in it
		if err != nil {
			return nil, unreadable(n, 0)
		}
		// checking if the document is blank or only tabs and spaces, if so its skipped
		if len(bytes.TrimSpace(doc)) == 0 {
			continue
		}
		var v any
		// checking if the document parses, the parser's error is left out, invoking parseError for one that doesnt, its defined below
		if err := yaml.Unmarshal(doc, &v); err != nil {
			return nil, unreadable(n, parseLine(err))
		}
		// invoking hiddenValue to find a value the parse dropped, its defined below
		// a key given twice, a merge that hides a value and a document after a bare ... each drop one, a << *anchor overridden by a key of its own doesnt
		h, err := hiddenValue(doc)
		if err != nil {
			return nil, unreadable(n, h.line)
		}
		switch h.why {
		case hiddenDuplicate:
			return nil, fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d, line %d has a key its mapping already has (content left out of this error, as it may hold secrets)", n, h.line)
		case hiddenMerge:
			return nil, fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d, line %d has a << merge that hides a value (content left out of this error, as it may hold secrets)", n, h.line)
		case hiddenDocument:
			return nil, fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d has another document after a ... or --- line in it (content left out of this error, as it may hold secrets)", n)
		}
		// checking if its an object, a document thats empty, a list or a plain value holds no object to scan
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		// checking if its a list or a readable snapshot, if so its items or manifests are the objects
		items, isList := m["items"].([]any)
		resources, isSnapshot := m["resources"].([]any)
		switch {
		case isList:
			// keeping each item thats an object
			for _, it := range items {
				if im, ok := it.(map[string]any); ok {
					out = append(out, im)
				}
			}
		case isSnapshot && m["kind"] == nil:
			// keeping each resource's manifest
			for _, r := range resources {
				if rm, ok := r.(map[string]any); ok {
					if mm, ok := rm["manifest"].(map[string]any); ok {
						out = append(out, mm)
					}
				}
			}
		case m["kind"] != nil:
			out = append(out, m)
		}
	}
}

// yamlLine finds the line number a yaml syntax error gives, after the prefix sigs.k8s.io/yaml puts on it
var yamlLine = regexp.MustCompile(`^(?:error converting YAML to JSON: )?yaml: line (\d+):`)

// unreadable takes a document number and the line a parse error gave, 0 when it gave none, and gives back the error without the parser's text
// that text can quote the content, a null or complex map key prints its value, a wrong tag too
func unreadable(n, line int) error {
	// checking if the line is known, if so it goes with the document
	if line > 0 {
		return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d doesn't parse at line %d (content left out of this error, as it may hold secrets)", n, line)
	}
	return fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d doesn't parse (content left out of this error, as it may hold secrets)", n)
}

// parseLine takes a yaml error and gives back the line it starts with, 0 when it starts with none
func parseLine(err error) int {
	m := yamlLine.FindStringSubmatch(err.Error())
	// checking if the error starts with its line
	if m == nil {
		return 0
	}
	line, _ := strconv.Atoi(m[1])
	return line
}

// hidden is a value the parse dropped, why it was dropped and the line its at
type hidden struct {
	why  int
	line int
}

// the reasons a value is dropped, none is 0
const (
	hiddenDuplicate = iota + 1
	hiddenMerge
	hiddenDocument
)

// hiddenValue takes a document that parses and gives back the first value the parse dropped, a zero hidden when it dropped none
// sigs.k8s.io/yaml reads keys YAML 1.1 style and turns each into a JSON string, so 1 and 0x1, or true and yes, are one key there, and the value of the first is dropped
// a merged key a key of its own or a later merge overrides drops a value too, unless it came from an alias, as its anchor is scanned where its defined
// it gives back an error, and the line from it, when the document doesnt parse as a node
func hiddenValue(doc []byte) (hidden, error) {
	dec := yamlv3.NewDecoder(bytes.NewReader(doc))
	var root yamlv3.Node
	// checking if the document parses as a node too, one of only comments holds none
	if err := dec.Decode(&root); errors.Is(err, io.EOF) {
		return hidden{}, nil
	} else if err != nil {
		return hidden{line: parseLine(err)}, err
	}
	// checking if another document follows a bare ..., the parse reads only the first
	var next yamlv3.Node
	if err := dec.Decode(&next); !errors.Is(err, io.EOF) {
		return hidden{why: hiddenDocument}, nil
	}
	w := &keyWalk{json: map[*yamlv3.Node][2]string{}, keys: map[*yamlv3.Node]map[string]string{}}
	var h hidden
	var walk func(*yamlv3.Node) error
	// walking each node, an alias isnt followed, its anchor is walked where its defined
	walk = func(nd *yamlv3.Node) error {
		// checking if its a mapping, if so its keys are checked
		if nd.Kind == yamlv3.MappingNode {
			if _, err := w.mapping(nd, &h); err != nil || h.why != 0 {
				return err
			}
		}
		for _, c := range nd.Content {
			if err := walk(c); err != nil || h.why != 0 {
				return err
			}
		}
		return nil
	}
	if err := walk(&root); err != nil {
		return hidden{}, err
	}
	return h, nil
}

// keyWalk keeps the JSON key and yaml v2 key of each key node and the keys of each mapping, so an anchor used many times is worked out once
type keyWalk struct {
	json map[*yamlv3.Node][2]string
	keys map[*yamlv3.Node]map[string]string
}

// where a key's value came from, a key of its own, a mapping merged inline, or an alias merged
const (
	fromOwn = iota + 1
	fromInline
	fromAlias
)

// mapping takes a mapping and gives back the JSON keys it ends with, its own and merged, as sigs.k8s.io/yaml reads them, each with its yaml v2 key
// it sets h to the first key that drops a value, a key or merge that overrides a value that didnt come from an alias, or one from an alias under another yaml v2 key
// yaml v2 keeps both of those, 8080 and "8080" say, and sigs.k8s.io/yaml keeps one of them at random, so the later value can be dropped
func (w *keyWalk) mapping(nd *yamlv3.Node, h *hidden) (map[string]string, error) {
	// checking if its been worked out already
	if keys, ok := w.keys[nd]; ok {
		return keys, nil
	}
	w.keys[nd] = map[string]string{}
	type origin struct {
		from  int
		typed string
	}
	seen := map[string]origin{}
	// set takes a key, its yaml v2 key, where its value came from and the line its at, and notes a value it drops
	set := func(key, typed string, from, line int) {
		// checking if it overrides a value that didnt come from an alias, or came from one under another yaml v2 key, the first one found is kept
		if prev, ok := seen[key]; ok && (prev.from != fromAlias || prev.typed != typed) && h.why == 0 {
			h.line = line
			h.why = hiddenMerge
			if prev.from == fromOwn && from == fromOwn {
				h.why = hiddenDuplicate
			}
		}
		seen[key] = origin{from, typed}
	}
	// merge takes one merged mapping or alias and sets each of its keys, as yaml v2 does into the map
	merge := func(m *yamlv3.Node, line int) error {
		from := fromInline
		// checking if its an alias, if so its anchor is what's merged
		for m.Kind == yamlv3.AliasNode && m.Alias != nil {
			m, from = m.Alias, fromAlias
		}
		// checking if its a mapping, the parse already refused anything else
		if m.Kind != yamlv3.MappingNode {
			return errors.New("a merge of something other than a mapping")
		}
		keys, err := w.mapping(m, h)
		if err != nil {
			return err
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			set(key, keys[key], from, line)
		}
		return nil
	}
	// going through each key in order, as yaml v2 sets them
	for i := 0; i+1 < len(nd.Content); i += 2 {
		k, v := nd.Content[i], nd.Content[i+1]
		// checking if its a << merge, if so its mapping, or each in a list, last first as earlier ones take precedence
		if k.Kind == yamlv3.ScalarNode && k.Value == "<<" && k.Tag == "!!merge" {
			if v.Kind == yamlv3.SequenceNode {
				for j := len(v.Content) - 1; j >= 0; j-- {
					if err := merge(v.Content[j], k.Line); err != nil {
						return nil, err
					}
				}
				continue
			}
			if err := merge(v, k.Line); err != nil {
				return nil, err
			}
			continue
		}
		key, typed, err := w.jsonKey(k)
		if err != nil {
			return nil, err
		}
		set(key, typed, fromOwn, k.Line)
	}
	for key, o := range seen {
		w.keys[nd][key] = o.typed
	}
	return w.keys[nd], nil
}

// plainString finds a plain key yaml v1.1 reads as a string as it is, one that starts with a letter and isnt a bool or null word
var plainString = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\-/]*$`)

// yaml11Words are the plain words that start with a letter yaml v1.1 reads as a bool or null, not a string
var yaml11Words = map[string]bool{
	"y": true, "Y": true, "yes": true, "Yes": true, "YES": true, "n": true, "N": true, "no": true, "No": true, "NO": true,
	"true": true, "True": true, "TRUE": true, "false": true, "False": true, "FALSE": true,
	"on": true, "On": true, "ON": true, "off": true, "Off": true, "OFF": true, "null": true, "Null": true, "NULL": true,
}

// jsonKey takes a key node and gives back the JSON key sigs.k8s.io/yaml turns it into, and the key yaml v2 reads first, as its type and value
// a quoted or plain word key is its value, any other is written as "<key>: 0" and read by sigs.k8s.io/yaml and yaml v2 themselves, an alias as its anchor
func (w *keyWalk) jsonKey(k *yamlv3.Node) (string, string, error) {
	// checking if its been worked out already
	if key, ok := w.json[k]; ok {
		return key[0], key[1], nil
	}
	n := k
	// checking if its an alias, if so its anchor is the key
	for n.Kind == yamlv3.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	var key, typed string
	switch {
	// checking if its quoted with no tag of its own, or a plain word, if so yaml v1.1 reads it as the string it is
	case n.Kind == yamlv3.ScalarNode && n.Style&yamlv3.TaggedStyle == 0 && utf8.ValidString(n.Value) &&
		(n.Style&(yamlv3.DoubleQuotedStyle|yamlv3.SingleQuotedStyle) != 0 || (n.Style == 0 && n.Tag == "!!str" && plainString.MatchString(n.Value) && !yaml11Words[n.Value])):
		key, typed = n.Value, "string:"+n.Value
	default:
		c := *n
		c.Anchor, c.HeadComment, c.LineComment, c.FootComment = "", "", "", ""
		b, err := yamlv3.Marshal(&yamlv3.Node{Kind: yamlv3.MappingNode, Content: []*yamlv3.Node{&c, {Kind: yamlv3.ScalarNode, Tag: "!!int", Value: "0"}}})
		if err != nil {
			return "", "", err
		}
		// invoking yaml.YAMLToJSON, its defined in sigs.k8s.io/yaml, and reading back the one key
		j, err := yaml.YAMLToJSON(b)
		if err != nil {
			return "", "", err
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(j, &m); err != nil || len(m) != 1 {
			return "", "", errors.New("a key that doesnt read back as one JSON key")
		}
		for key = range m {
			break
		}
		// invoking yaml v2 on the same line, as sigs.k8s.io/yaml does first, and reading back the one key as its type and value
		var v2 map[any]any
		if err := yamlv2.Unmarshal(b, &v2); err != nil || len(v2) != 1 {
			return "", "", errors.New("a key that doesnt read back as one yaml v2 key")
		}
		for k2 := range v2 {
			typed = fmt.Sprintf("%T:%v", k2, k2)
			// checking if its NaN, if so it matches no other key, as yaml v2 keeps every NaN key
			if f, ok := k2.(float64); ok && f != f {
				typed = fmt.Sprintf("%T:%p", k2, k)
			}
		}
	}
	w.json[k] = [2]string{key, typed}
	return key, typed, nil
}

// scanObject takes a file and an object from it and gives back a hit for each value the redactor would replace
func scanObject(file string, m map[string]any) []scanHit {
	kind, _ := m["kind"].(string)
	meta, _ := m["metadata"].(map[string]any)
	ns, _ := meta["namespace"].(string)
	name, _ := meta["name"].(string)
	object := kind + " " + name
	// checking if its namespaced, if so the namespace comes first
	if ns != "" {
		object = kind + " " + ns + "/" + name
	}
	var hits []scanHit
	// invoking redact.Scan to find the values, its defined in pkg/redact/embedded.go
	for _, h := range redact.Scan(m) {
		hits = append(hits, scanHit{file: file, object: object, path: h.Path, why: h.Why})
	}
	return hits
}

// writeScan writes the hits grouped by rule, each with its file, object and path, the rules and hits in a fixed order
func writeScan(w io.Writer, hits []scanHit) {
	slices.SortFunc(hits, func(a, b scanHit) int {
		// ordering by rule, then file, object and path
		return strings.Compare(a.why+"\x00"+a.file+"\x00"+a.object+"\x00"+a.path, b.why+"\x00"+b.file+"\x00"+b.object+"\x00"+b.path)
	})
	last := ""
	// writing a heading for each rule, then its hits
	for _, h := range hits {
		// checking if its a new rule
		if h.why != last {
			// checking if a rule came before, if so a blank line separates them
			if last != "" {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, h.why)
			last = h.why
		}
		fmt.Fprintf(w, "  %s  %s  %s\n", h.file, h.object, h.path)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
