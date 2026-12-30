// hides every key that looks like a secret in what a translation says, its decisions, notes, reasons and lists
// its done once, on the finished result, so no line that names a key has to remember to, and every lookup before it reads the keys as written
// the patches' ops and the objects written keep the keys, the target needs them

package translate

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// hideKeys takes a result and the objects its about, and replaces each of their keys that looks like a secret with its stand-in in everything the result says
func hideKeys(r *Result, objs []*unstructured.Unstructured) {
	keys := map[string]bool{}
	// invoking collectKeys for every name in each object that a reason could show, its defined below
	for _, o := range objs {
		collectKeys(o.Object, "", func(k string) { keys[k] = true })
	}
	texts := said(r)
	// stands gives each way a secret-looking key can be written its stand-in, numbered in the keys' order, so every run numbers them alike
	var labels redact.Labeler
	stands := map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		// a key is written as it is, or as a JSON pointer writes it, a table cell keeps its characters
		forms := []string{k, escape(k)}
		if !slices.ContainsFunc(texts, func(t *string) bool {
			return slices.ContainsFunc(forms, func(f string) bool { return strings.Contains(*t, f) })
		}) {
			continue
		}
		// invoking Qualified to judge it and give its stand-in, its defined in pkg/redact/label.go
		if shown := labels.Qualified(k); shown != k {
			for _, f := range forms {
				stands[f] = shown
			}
		}
	}
	if len(stands) == 0 {
		return
	}
	// the longest first, so a key that holds another is replaced whole
	var pairs []string
	for _, f := range slices.SortedFunc(maps.Keys(stands), func(a, b string) int { return cmp.Or(len(b)-len(a), strings.Compare(a, b)) }) {
		pairs = append(pairs, f, stands[f])
	}
	hide := strings.NewReplacer(pairs...)
	for _, t := range texts {
		*t = hide.Replace(*t)
	}
}

// said gives back every text of a result that's shown to a person, to change in place
func said(r *Result) []*string {
	var out []*string
	for i := range r.Decisions {
		out = append(out, &r.Decisions[i].What)
	}
	for i := range r.Patches {
		for j := range r.Patches[i].Why {
			out = append(out, &r.Patches[i].Why[j])
		}
	}
	for i := range r.Notes {
		out = append(out, &r.Notes[i])
	}
	for _, list := range [][]Lost{r.Lost, r.Warnings} {
		for i := range list {
			out = append(out, &list[i].What, &list[i].Why, &list[i].ToDo)
		}
	}
	return out
}

// collectKeys takes part of an object and the field it sits under, and calls add with each name in it that's a key, at any depth
// that's every map's keys, like annotations, labels, data and a params' fields, the values of fields named key, like a taint's, and the finalizers
func collectKeys(v any, field string, add func(string)) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			add(k)
			collectKeys(child, k, add)
		}
	case []any:
		for _, item := range x {
			collectKeys(item, field, add)
		}
	case string:
		if field == "key" || field == "finalizers" {
			add(x)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
