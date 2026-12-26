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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	yamlv3 "go.yaml.in/yaml/v3"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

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
		// invoking duplicateKey to find a key given twice in one mapping, its defined below
		// one hides a value from the scan, a << merge overridden by a key of its own doesnt
		if line, err := duplicateKey(doc); err != nil {
			return nil, unreadable(n, line)
		} else if line > 0 {
			return nil, fmt.Errorf("can't be read as YAML or JSON, so it wasn't scanned: document %d, line %d has a key its mapping already has (content left out of this error, as it may hold secrets)", n, line)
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

// duplicateKey takes a document that parses and gives back the line of a key its mapping already has, 0 when theres none
// a << merge key is left out, so a key that overrides a merged one isnt a duplicate
// it gives back an error, and the line from it, when the document doesnt parse as a node
func duplicateKey(doc []byte) (int, error) {
	var root yamlv3.Node
	// checking if the document parses as a node too
	if err := yamlv3.Unmarshal(doc, &root); err != nil {
		return parseLine(err), err
	}
	// walking each node, an alias isnt followed, its anchor is walked where its defined
	var walk func(*yamlv3.Node) int
	walk = func(nd *yamlv3.Node) int {
		// checking if its a mapping, if so each literal key must be new
		if nd.Kind == yamlv3.MappingNode {
			seen := map[string]bool{}
			for i := 0; i+1 < len(nd.Content); i += 2 {
				k := nd.Content[i]
				// checking if its a scalar key thats not a merge, if so it must not have come before
				if k.Kind == yamlv3.ScalarNode && k.Tag != "!!merge" {
					if seen[k.Value] {
						return k.Line
					}
					seen[k.Value] = true
				}
			}
		}
		for _, c := range nd.Content {
			if line := walk(c); line > 0 {
				return line
			}
		}
		return 0
	}
	return walk(&root), nil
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
