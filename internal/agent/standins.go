// widens the reported values whose steps hold a stand-in, so a key renamed, added or removed since the report cant leave its value unblanked

package agent

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// standInStep matches a stand-in as a report step names it, redacted-key or redacted-key-N, the shape pkg/redact numbers them in
var standInStep = regexp.MustCompile(`^redacted-key(?:-([2-9]|[1-9][0-9]+))?$`)

// plainKey matches a map key a path shows after a dot, any other is quoted in brackets, as diff writes paths
var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// widenStandIns takes a snapshot and the reported values, and gives back the values with one more for every secret-looking sibling of a stand-in step
// a stand-in like redacted-key-2 is resolved by numbering the map's secret-looking keys again, so once those keys change the step can name another key or none
// blanking every secret-looking sibling at that step blanks the reported value wherever its key went, at the cost of blanking values nobody reported
func widenStandIns(s *snapshotv1alpha1.Snapshot, values []agentprotocol.ReportedValue) []agentprotocol.ReportedValue {
	out := slices.Clone(values)
	seen := map[string]bool{}
	// remembering the values as given, so a sibling already reported isnt added twice
	for _, v := range values {
		seen[valueKey(v, v.Keys)] = true
	}
	// going through the values that hold a stand-in step
	for _, v := range values {
		if !holdsStandIn(v.Keys) {
			continue
		}
		// going through the objects the value is about
		for _, r := range s.GetResources() {
			if !redact.ReportedMatches(v, r) {
				continue
			}
			dec := json.NewDecoder(strings.NewReader(r.GetManifestJson()))
			dec.UseNumber()
			var root any
			// a manifest that isnt JSON is left to BlankReported, which says so
			if dec.Decode(&root) != nil {
				continue
			}
			// invoking expand for every concrete set of steps the value can mean, its defined below
			for _, keys := range expand(root, v.Keys) {
				if seen[valueKey(v, keys)] || !redact.ValidReportedKeys(keys) {
					continue
				}
				seen[valueKey(v, keys)] = true
				w := v
				w.Keys = keys
				w.Path = pathOf(keys)
				out = append(out, w)
			}
		}
	}
	return out
}

// holdsStandIn tells if any key or name step is a stand-in
func holdsStandIn(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return len(k) > 2 && (k[:2] == "f:" || k[:2] == "n:") && standInStep.MatchString(k[2:])
	})
}

// valueKey names a value with its steps, for telling two apart
func valueKey(v agentprotocol.ReportedValue, keys []string) string {
	g := "\x00"
	if v.Group != nil {
		g = *v.Group
	}
	return strings.Join(append([]string{g, v.Kind, v.Namespace, v.Name}, keys...), "\x00")
}

// expand takes a manifest and steps, and gives back every set of steps they reach, a stand-in step reaching each secret-looking sibling and a key of that name, if theres one
// each sibling is named by its own key when it fits a step, else by its stand-in, which BlankResource resolves among the same siblings
func expand(root any, keys []string) [][]string {
	type at struct {
		v     any
		steps []string
	}
	front := []at{{v: root}}
	// going down the steps, each one widening the front at a stand-in
	for _, k := range keys {
		var next []at
		for _, f := range front {
			// invoking children for the values the step names, its defined below
			for _, c := range children(f.v, k) {
				next = append(next, at{v: c.v, steps: append(slices.Clone(f.steps), c.step)})
			}
		}
		front = next
	}
	out := make([][]string, 0, len(front))
	for _, f := range front {
		out = append(out, f.steps)
	}
	return out
}

// child is one value below a step and the step that names it
type child struct {
	v    any
	step string
}

// children gives back the values step k names in v, for a stand-in every secret-looking sibling, and the key or item written the same way if theres one
func children(v any, k string) []child {
	if len(k) < 2 {
		return nil
	}
	kind, name := k[:2], k[2:]
	switch c := v.(type) {
	case map[string]any:
		if kind != "f:" {
			return nil
		}
		keys := make([]string, 0, len(c))
		for key := range c {
			keys = append(keys, key)
		}
		var out []child
		// checking if the map has the key as written, if so its one of them
		if x, ok := c[name]; ok {
			out = append(out, child{x, k})
		}
		if !standInStep.MatchString(name) {
			return out
		}
		// invoking redact.SiblingLabels for the secret-looking keys, each is one of them, its defined in pkg/redact/label.go
		labels := redact.SiblingLabels(keys)
		for _, key := range sortedLabels(labels) {
			if key != name {
				out = append(out, child{c[key], "f:" + stepName(key, labels[key])})
			}
		}
		return out
	case []any:
		switch kind {
		case "i:":
			i, err := strconv.Atoi(name)
			if err != nil || i < 0 || i >= len(c) {
				return nil
			}
			return []child{{c[i], k}}
		case "n:":
			names := itemNames(c)
			var out []child
			// checking if an item has the name as written, if so its one of them
			if it, ok := itemNamed(c, name); ok {
				out = append(out, child{it, k})
			}
			if !standInStep.MatchString(name) {
				return out
			}
			labels := redact.SiblingLabels(names)
			// every secret-looking item name is one of them
			for _, n := range sortedLabels(labels) {
				if it, ok := itemNamed(c, n); ok && n != name {
					out = append(out, child{it, "n:" + stepName(n, labels[n])})
				}
			}
			return out
		}
	}
	return nil
}

// stepName gives back how a step names a sibling, its own name when a step can hold it, else its stand-in
// a name of the stand-in shape is never used as itself, BlankResource would read it as a stand-in
func stepName(name, label string) string {
	if len("f:"+name) <= redact.MaxReportedKeyLen && !standInStep.MatchString(name) {
		return name
	}
	return label
}

// sortedLabels gives back a map's keys in order, so the values added are the same each time
func sortedLabels(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// itemNames gives back the string names of a list's items
func itemNames(l []any) []string {
	var out []string
	for _, it := range l {
		if m, ok := it.(map[string]any); ok {
			if n, ok := m["name"].(string); ok {
				out = append(out, n)
			}
		}
	}
	return out
}

// itemNamed gives back the first item of l whose name is name
func itemNamed(l []any, name string) (any, bool) {
	for _, it := range l {
		if m, ok := it.(map[string]any); ok && m["name"] == name {
			return it, true
		}
	}
	return nil, false
}

// pathOf writes steps as a path for people, data.DB_URL or containers[web].env[DB_URL].value, its names judged again by redact.SafePath when its recorded
func pathOf(keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		name := k[2:]
		switch {
		case k[:2] != "f:":
			b.WriteString("[" + name + "]")
		case !plainKey.MatchString(name):
			b.WriteString("[" + strconv.Quote(name) + "]")
		default:
			if b.Len() > 0 {
				b.WriteString(".")
			}
			b.WriteString(name)
		}
	}
	return b.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
