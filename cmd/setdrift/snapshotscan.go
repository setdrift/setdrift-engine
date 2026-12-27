// the snapshot scan command, it reads what an export wrote and lists each value this version's redactor would replace, by path and rule, never the value
// an export an older version wrote can hold a credential that version missed, this is how to find each one to rotate

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// scanHit is one value found, the file its in, the object, the path and the rule
// hidden are the values of the fields that name the object which hold a hit, each with its stand-in, so the file's path never shows them
type scanHit struct {
	file, object, path, why string
	hidden                  []hiddenValue
}

// hiddenValue is a value of a field that names an object and holds a credential, and the stand-in shown in its place
type hiddenValue struct {
	value, standIn string
}

// identityStandIns are, for each field that names an object, the stand-in shown in place of its value
var identityStandIns = map[string]string{
	"apiVersion":            "(apiVersion hidden)",
	"kind":                  "(kind hidden)",
	"metadata.namespace":    "(namespace hidden)",
	"metadata.name":         "(name hidden)",
	"metadata.generateName": "(name hidden)",
}

// partHidden is the stand-in for a part of a path that holds a credential by itself, not one an object's field gave
const partHidden = "(hidden)"

// hidePath takes a file's path and the values to hide, and gives back the path with each part that holds one, in any case, as its stand-in
// an export names its directories and files after an object's namespace, kind and name, like namespaces/<namespace>/configmap/app-<name>.yaml
// it changes some of them, a : becomes _ and a long name is cut and hashed, so each part, URL-decoded too, is also judged by itself, as a name is (redact.NameCredential)
func hidePath(p string, hidden []hiddenValue) string {
	parts := strings.Split(filepath.ToSlash(p), "/")
	// going through the parts, each is replaced by the stand-in of the first value it holds, or by partHidden when it holds a credential itself
	for i, part := range parts {
		forms := []string{part}
		// checking if it decodes to something else, if so thats judged too
		if dec, err := url.PathUnescape(part); err == nil && dec != part {
			forms = append(forms, dec)
		}
	forms:
		for _, f := range forms {
			lower := strings.ToLower(f)
			for _, h := range hidden {
				if h.value != "" && strings.Contains(lower, strings.ToLower(h.value)) {
					parts[i] = h.standIn
					break forms
				}
			}
			// invoking redact.NameCredential, its defined in pkg/redact/embedded.go
			if redact.NameCredential(f) != "" {
				parts[i] = partHidden
				break
			}
		}
	}
	return filepath.FromSlash(strings.Join(parts, "/"))
}

// scanError takes a file's path and an error reading it and gives back the error with the path hidden as hidePath does, an error that names the path itself, like os.ReadFile's, gives only its cause
func scanError(p string, err error) error {
	msg := err.Error()
	var pe *fs.PathError
	// checking if the error names a path, if so only what happened is kept
	if errors.As(err, &pe) {
		msg = pe.Op + ": " + pe.Err.Error()
	}
	// invoking hidePath, its defined above
	return fmt.Errorf("%s: %s", hidePath(p, nil), msg)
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
					// invoking scanError so the error shows no part of the path that holds a credential, its defined above
					if err != nil {
						return scanError(p, err)
					}
					if d.IsDir() {
						return nil
					}
					// invoking scanFile to read the objects in the file and scan each, its defined below
					found, ok, err := scanFile(p)
					if err != nil {
						return scanError(p, err)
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
			// collecting every value hidden in any object, so no file's path shows one, a file can be in a directory named after an object another file holds
			var hidden []hiddenValue
			for _, h := range hits {
				hidden = append(hidden, h.hidden...)
			}
			// invoking hidePath on each file, its defined above
			for i := range hits {
				hits[i].file = hidePath(hits[i].file, hidden)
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
		var hits []scanHit
		// invoking documents to split the file into objects, its defined below
		for _, m := range documents(b) {
			hits = append(hits, scanObject(p, m)...)
		}
		return hits, true, nil
	}
	return nil, false, nil
}

// documents takes a file of YAML or JSON and gives back the objects in it, a list's items, and a readable snapshot's manifests
func documents(b []byte) []map[string]any {
	var out []map[string]any
	// going through the YAML documents, JSON is one
	for _, doc := range bytes.Split(b, []byte("\n---")) {
		var m map[string]any
		// checking if the document parses as an object
		if yaml.Unmarshal(doc, &m) != nil || m == nil {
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
	return out
}

// scanObject takes a file and an object from it and gives back a hit for each value the redactor would replace
// the object is named by its kind, namespace and name, a stand-in like (name hidden) in place of one that holds a hit, so the label never shows the value
func scanObject(file string, m map[string]any) []scanHit {
	// invoking redact.Scan to find the values, its defined in pkg/redact/embedded.go
	found := redact.Scan(m)
	// shown takes a field of the label, its path and its stand-in, and gives back the field, or the stand-in when a hit is in it
	shown := func(v any, path, standIn string) string {
		s, _ := v.(string)
		// checking each hit for one at the field or under it
		for _, h := range found {
			if h.Path == path || strings.HasPrefix(h.Path, path+".") || strings.HasPrefix(h.Path, path+"[") {
				return standIn
			}
		}
		return s
	}
	meta, _ := m["metadata"].(map[string]any)
	kind := shown(m["kind"], "kind", "(kind hidden)")
	ns := shown(meta["namespace"], "metadata.namespace", "(namespace hidden)")
	name := shown(meta["name"], "metadata.name", "(name hidden)")
	object := kind + " " + name
	// checking if its namespaced, if so the namespace comes first
	if ns != "" {
		object = kind + " " + ns + "/" + name
	}
	var hidden []hiddenValue
	// going through the hits, keeping the value of each field that names the object and holds one
	for _, h := range found {
		standIn, ok := identityStandIns[h.Path]
		if !ok {
			continue
		}
		v, _, _ := unstructured.NestedString(m, strings.Split(h.Path, ".")...)
		hidden = append(hidden, hiddenValue{value: v, standIn: standIn})
	}
	hits := make([]scanHit, 0, len(found))
	for _, h := range found {
		hits = append(hits, scanHit{file: file, object: object, path: h.Path, why: h.Why, hidden: hidden})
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
