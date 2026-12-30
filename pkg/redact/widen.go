// widens a reported field whose steps can drift, a stand-in or an index, to every secret-looking sibling, so a key or item added, removed, renamed or moved since the report cant leave the reported value unblanked
// the agent before it sends and the platform when it rewrites what it stored both blank through BlankResourceWidened, so the two give the same bytes and the same hash

package redact

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// BlankReportedWidened is BlankReported with each value widened by BlankResourceWidened, and gives back how many values blanked a field
func BlankReportedWidened(s *snapshotv1alpha1.Snapshot, values []agentprotocol.ReportedValue) (int, error) {
	n := 0
	var firstErr error
	// going through the values in order, then the objects, the way the platform's rewrite goes, so both blank in the same order
	for _, v := range values {
		for _, r := range s.GetResources() {
			if !ReportedMatches(v, r) {
				continue
			}
			ok, err := BlankResourceWidened(r, v.Keys, v.Path)
			// keeping the first error and going on, one bad manifest doesnt keep the rest from being blanked
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if ok {
				n++
			}
		}
	}
	return n, firstErr
}

// BlankResourceWidened is BlankResource for every field keys can mean in r now, and gives back if anything changed
// a stand-in step, like f:redacted-key-2, means each secret-looking key or item name there, and an index step into a list of strings means each secret-looking string there, besides the step as written
// blanking values nobody reported is the cost, a reported value left unblanked because its neighbors changed is never accepted
func BlankResourceWidened(r *snapshotv1alpha1.Resource, keys []string, path string) (bool, error) {
	// invoking BlankResource for the steps as written first, its errors and its checks are the same as ever
	changed, err := BlankResource(r, keys, path)
	if err != nil || !ValidReportedKeys(keys) || !mayDrift(keys) {
		return changed, err
	}
	dec := json.NewDecoder(strings.NewReader(r.GetManifestJson()))
	dec.UseNumber()
	var root any
	if err := dec.Decode(&root); err != nil {
		return changed, errReportedDecode
	}
	// invoking widenSteps for every other set of steps the field can mean, its defined below
	for _, steps := range widenSteps(root, keys) {
		if slices.Equal(steps, keys) || !ValidReportedKeys(steps) {
			continue
		}
		ok, err := BlankResource(r, steps, stepPath(steps))
		if err != nil {
			return changed, err
		}
		changed = changed || ok
	}
	return changed, nil
}

// mayDrift tells if a step can name another field once the manifest changes, a stand-in or an index
func mayDrift(keys []string) bool {
	return slices.ContainsFunc(keys, func(k string) bool {
		return k[:2] == "i:" || ((k[:2] == "f:" || k[:2] == "n:") && standInShape.MatchString(k[2:]))
	})
}

// widenAt is one value reached and the steps that reach it
type widenAt struct {
	v     any
	steps []string
}

// widenSteps takes a manifest and steps, and gives back every set of steps they can mean, each step widened by widenChildren
func widenSteps(root any, keys []string) [][]string {
	front := []widenAt{{v: root}}
	// going down the steps, the front widening at each step that can drift
	for _, k := range keys {
		var next []widenAt
		for _, f := range front {
			// invoking widenChildren for the values the step can mean, its defined below
			for _, c := range widenChildren(f.v, k) {
				next = append(next, widenAt{v: c.v, steps: append(slices.Clone(f.steps), c.steps...)})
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

// widenChildren gives back the values step k can mean in v, each with its step
// the step as written when v has it, and for a stand-in each secret-looking key or item name, for an index into strings each secret-looking string
func widenChildren(v any, k string) []widenAt {
	kind, name := k[:2], k[2:]
	switch c := v.(type) {
	case map[string]any:
		if kind != "f:" {
			return nil
		}
		var out []widenAt
		// checking if the map has the key as written, if so its one of them
		if x, ok := c[name]; ok {
			out = append(out, widenAt{x, []string{k}})
		}
		if !standInShape.MatchString(name) {
			return out
		}
		keys := make([]string, 0, len(c))
		for key := range c {
			keys = append(keys, key)
		}
		// invoking SiblingLabels for the secret-looking keys, each is one of them, its defined in label.go
		labels := SiblingLabels(keys)
		for _, key := range sortedNames(labels) {
			if key != name {
				out = append(out, widenAt{c[key], []string{"f:" + widenName(key, labels[key])}})
			}
		}
		return out
	case []any:
		switch kind {
		case "i:":
			// invoking index for the step as written, its defined in reported.go
			i := index(c, k)
			var out []widenAt
			if i >= 0 {
				out = append(out, widenAt{c[i], []string{k}})
			}
			// checking if the step is into strings, if so each secret-looking one is one of them, judged as SiblingLabels judges a name
			if i >= 0 {
				if _, ok := c[i].(string); !ok {
					return out
				}
			}
			var strs []string
			for _, it := range c {
				if s, ok := it.(string); ok {
					strs = append(strs, s)
				}
			}
			labels := SiblingLabels(strs)
			for j, it := range c {
				if s, ok := it.(string); ok && j != i && labels[s] != "" {
					out = append(out, widenAt{it, []string{"i:" + strconv.Itoa(j)}})
				}
			}
			return out
		case "n:":
			var out []widenAt
			// checking if an item has the name as written, if so its one of them
			if j := namedItem(c, name); j >= 0 {
				out = append(out, widenAt{c[j], []string{k}})
			}
			if !standInShape.MatchString(name) {
				return out
			}
			// invoking itemNames and SiblingLabels for the secret-looking item names, theyre defined in reported.go and label.go
			labels := SiblingLabels(itemNames(c))
			for _, n := range sortedNames(labels) {
				if j := namedItem(c, n); j >= 0 && n != name {
					out = append(out, widenAt{c[j], []string{"n:" + widenName(n, labels[n])}})
				}
			}
			return out
		}
	}
	return nil
}

// namedItem gives back the position of the first item of l named name, or -1
func namedItem(l []any, name string) int {
	for i, it := range l {
		if m, ok := it.(map[string]any); ok && m["name"] == name {
			return i
		}
	}
	return -1
}

// widenName gives back how a step names a sibling, its own name when a step can hold it, else its stand-in
// a name of the stand-in shape is never used as itself, BlankResource would read it as a stand-in
func widenName(name, label string) string {
	if len("f:"+name) <= MaxReportedKeyLen && !standInShape.MatchString(name) {
		return name
	}
	return label
}

// sortedNames gives back a map's keys in order, so the fields blanked are the same each time
func sortedNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// plainStep matches a map key a path shows after a dot, any other is quoted in brackets, as diff writes paths
var plainStep = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// stepPath writes steps as a path for people, data.DB_URL or containers[web].args[2], BlankResource judges its names again with SafePath
func stepPath(keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		name := k[2:]
		switch {
		case k[:2] != "f:":
			b.WriteString("[" + name + "]")
		case !plainStep.MatchString(name):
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
