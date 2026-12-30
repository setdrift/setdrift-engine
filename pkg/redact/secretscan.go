// the Secret half of Scan, it finds a core Secret whose values arent the placeholder the redactor writes, like one an older tool or a person wrote, never giving back the value

package redact

import (
	"encoding/base64"
	"fmt"
	"maps"
	"slices"
)

// secretWhy is the rule a Secret value that isnt the placeholder is listed under
const secretWhy = "a Secret value that isn't redacted"

// lastAppliedWhy is the rule a Secret's last-applied annotation is listed under
const lastAppliedWhy = "a Secret's last-applied annotation, a copy of its values"

// placeholders are the values the redactor writes in a Secret, before base64
var placeholders = []string{Placeholder, DockerConfigJSONPlaceholder, DockerCfgPlaceholder}

// redactedValue takes a value from a Secret's data or stringData and whether its base64, and tells if it holds nothing to rotate, the placeholder, empty or null
func redactedValue(v any, encoded bool) bool {
	if v == nil {
		return true
	}
	s, ok := v.(string)
	// checking if its not a string, if so its not something the redactor wrote
	if !ok {
		return false
	}
	if s == "" {
		return true
	}
	// checking if its base64, if so its the placeholder once decoded
	if encoded {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return false
		}
		s = string(b)
	}
	return slices.Contains(placeholders, s)
}

// secretHits takes a core Secret and gives back a hit for each value in data or stringData that isnt the placeholder, and one for its last-applied annotation
func secretHits(obj map[string]any, labels *Labeler) []Hit {
	var hits []Hit
	// invoking secretFields to find the values, its defined below
	for _, p := range secretFields(obj) {
		hits = append(hits, Hit{Path: labels.PathIn(obj, p), Why: secretWhy})
	}
	// going through the keys of data and stringData, a key that looks like a credential itself is a hit, as the redactor renames it, invoking secretLabel, its defined in label.go
	for _, field := range []string{"data", "stringData"} {
		m, _ := obj[field].(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if secretLabel(k) {
				hits = append(hits, Hit{Path: labels.PathIn(obj, field+"."+k), Why: "a Secret key that looks like a credential"})
			}
		}
	}
	meta, _ := obj["metadata"].(map[string]any)
	ann, _ := meta["annotations"].(map[string]any)
	// checking the rest of its metadata as any object's is, so a credential in another annotation or a label is found, invoking Scan on a ConfigMap holding only that metadata
	if meta != nil {
		rest := maps.Clone(meta)
		if ann != nil {
			others := maps.Clone(ann)
			delete(others, lastAppliedAnnotation)
			rest["annotations"] = others
		}
		hits = append(hits, Scan(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": rest})...)
	}
	// checking if it carries the last-applied annotation, the redactor always removes it from a Secret, so one thats there is a copy of the Secret as it was applied
	// its never read for placeholders, as JSON can give a key twice and a reader takes only one
	if v, ok := ann[lastAppliedAnnotation]; ok && v != nil && v != "" {
		hits = append(hits, Hit{Path: "metadata.annotations." + lastAppliedAnnotation, Why: lastAppliedWhy})
	}
	return hits
}

// secretFields takes a Secret and gives back the path of each value in data and stringData that isnt the placeholder, in sorted order
// a field thats not a map is its own path, as its not one the redactor wrote
func secretFields(obj map[string]any) []string {
	var paths []string
	for _, field := range []string{"data", "stringData"} {
		raw, ok := obj[field]
		if !ok || raw == nil {
			continue
		}
		m, ok := raw.(map[string]any)
		if !ok {
			paths = append(paths, field)
			continue
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			// invoking redactedValue, its defined above, data is base64 and stringData isnt
			if !redactedValue(m[k], field == "data") {
				paths = append(paths, field+"."+k)
			}
		}
	}
	return paths
}

// coreSecret takes a value and tells if its a core Secret, kind Secret with apiVersion v1 or none
func coreSecret(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || m["kind"] != "Secret" {
		return false
	}
	av, has := m["apiVersion"]
	return !has || av == "v1"
}

// nestedSecretHits takes a value and gives back the hits of each Secret inside it, at any depth, like in a List in a List, a Template's objects or a top-level array
// root says whether v itself is checked, Scan checks an object on its own, and each path is from v, its keys judged by labels
func nestedSecretHits(v any, root bool, labels *Labeler) []Hit {
	var hits []Hit
	var each func(n any, path string, top bool)
	each = func(n any, path string, top bool) {
		// checking if its a Secret, if so its hits are given under its path and whats in it isnt walked further
		if !top && coreSecret(n) {
			// its own numbering, judging from the same budget
			own := Labeler{budget: labels.judging()}
			for _, h := range secretHits(n.(map[string]any), &own) {
				p := h.Path
				if path != "" {
					p = path + "." + h.Path
				}
				hits = append(hits, Hit{Path: labels.PathIn(v, p), Why: h.Why})
			}
			return
		}
		switch c := n.(type) {
		case map[string]any:
			for _, k := range slices.Sorted(maps.Keys(c)) {
				p := k
				if path != "" {
					p = path + "." + k
				}
				each(c[k], p, false)
			}
		case []any:
			for i, it := range c {
				each(it, fmt.Sprintf("%s[%d]", path, i), false)
			}
		}
	}
	each(v, "", !root)
	return hits
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
