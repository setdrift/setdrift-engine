// moves a translated overlay into the namespace of one run, so two runs of a case on one cluster never share a namespace

package compare

import (
	"bytes"
	"fmt"
	"strings"

	"sigs.k8s.io/yaml"
)

// RunLabel is the label every object of a run carries, the cleanup deletes by it
const RunLabel = "setdrift.io/e2e-run"

// Renamespace takes a multi-document YAML stream, the source namespace, the run's namespace for it and the run's id
// it moves every object of the source namespace into the run's, drops Namespace objects, which the runner makes itself with the run's label, and labels every object with the run
// an object of another namespace is refused, since an overlay of a case should only hold the case's namespace
func Renamespace(stream []byte, from, to, run string) ([]byte, error) {
	if err := CheckRunID(run); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(to, Prefix(run)) {
		return nil, fmt.Errorf("namespace %s isnt the run's, it must start %s", to, Prefix(run))
	}
	var out bytes.Buffer
	for _, doc := range splitDocs(stream) {
		var o map[string]any
		if err := yaml.Unmarshal(doc, &o); err != nil {
			return nil, err
		}
		if len(o) == 0 {
			continue
		}
		if o["kind"] == "Namespace" {
			continue
		}
		md, _ := o["metadata"].(map[string]any)
		if md == nil {
			md = map[string]any{}
			o["metadata"] = md
		}
		switch ns, _ := md["namespace"].(string); ns {
		case from:
			md["namespace"] = to
		case "":
			// a cluster-scoped object is left where it is, only its label marks it the run's
		default:
			return nil, fmt.Errorf("%s %v is in namespace %s, not the case's %s", o["kind"], md["name"], ns, from)
		}
		labels, _ := md["labels"].(map[string]any)
		if labels == nil {
			labels = map[string]any{}
		}
		labels[RunLabel] = run
		md["labels"] = labels
		b, err := yaml.Marshal(o)
		if err != nil {
			return nil, err
		}
		if out.Len() > 0 {
			out.WriteString("---\n")
		}
		out.Write(b)
	}
	return out.Bytes(), nil
}

// splitDocs takes a YAML stream and gives back its documents
func splitDocs(b []byte) [][]byte {
	var out [][]byte
	var cur []string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimRight(line, " ") == "---" {
			out = append(out, []byte(strings.Join(cur, "\n")))
			cur = nil
			continue
		}
		cur = append(cur, line)
	}
	return append(out, []byte(strings.Join(cur, "\n")))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
