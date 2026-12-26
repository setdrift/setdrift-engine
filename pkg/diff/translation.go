// compares through a translation, sorting each difference between the source cluster and the target into translated on purpose, decided, not moved by design or real
// it lines up four versions of each object, the source as exported (E), the export translated (T, the overlay built), the source now (A) and the target now (B)
// so a field translate changed is known from the overlay itself, and a change made since on either side still shows as real

package diff

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// Translation is a translation to compare through, what ApplyTranslation sorts the differences by
type Translation struct {
	// Code names it, like te2g
	Code string
	// Exported are the source's objects as the export took them (E), by key, as decoded JSON
	Exported map[Key]any
	// Translated is the export's generic set through the translation's overlay (T), by key, as decoded JSON
	Translated map[Key]any
	// NotMoved says why an exported object isnt in the translation by design, like a Secret whose values never move, empty when it isnt one of those
	NotMoved func(Key) string
	// Explain says why an object of the target differs on purpose, from the translation's decisions, empty when no decision explains it
	Explain func(manifest any) string
	// Kept says a ServiceAccount of the target keeps its cloud identity by the translation's decision, and the step outside the cluster that makes it work, empty when it doesnt
	Kept func(manifest any) string
}

// Sorted is a difference sorted out of the real ones, with why
type Sorted struct {
	// Object is the resource the difference is on
	Object Object `json:"object"`
	// Why says what it was sorted as, one reason per line
	Why []string `json:"why"`
	// Fields are the fields it covers, for a resource in both
	Fields []Field `json:"fields,omitempty"`
}

// ApplyTranslation sorts the result's differences through the translation, A is the source and B the target
// what the translation changed on purpose goes to Translated, what its decisions explain to Decided, what the export never moves to NotMoved, and only the rest stays a difference
func (r *Result) ApplyTranslation(t Translation) {
	r.Translation = t.Code
	var changed []Change
	// sorting the fields of each changed resource
	for _, c := range r.Changed {
		// both read without the translation's own annotations, as A and B were compared
		e, t2 := WithoutTranslationMark(t.Exported[c.A.Key]), WithoutTranslationMark(t.Translated[c.A.Key])
		var kept, translated []Field
		// going through each differing field
		for _, f := range c.Fields {
			// invoking sortField to tell what this field is, its defined below
			switch kind, reason := t.sortField(c, f, e, t2); kind {
			case sortedTranslated:
				translated = append(translated, f)
			default:
				kept = append(kept, f)
				// checking if the field came with a reason, if so the change carries it once
				if reason != "" {
					c.Reasons = appendOnce(c.Reasons, reason)
				}
			}
		}
		// checking if the translation changed any of its fields, if so they go to Translated together
		if len(translated) > 0 {
			r.Translated = append(r.Translated, Sorted{Object: c.B, Why: []string{"changed by the translation"}, Fields: translated})
		}
		// a resource stays changed when a real field differs, or it only differs in the clusters' own values, which shows on its own
		if len(kept) > 0 || (len(c.Fields) == 0 && len(c.EnvFields) > 0) {
			c.Fields = kept
			changed = append(changed, c)
		} else {
			r.AsTranslated++
		}
	}
	r.Changed = changed

	var onlyA []Object
	// sorting each object only the source has
	for _, o := range r.OnlyA {
		_, exported := t.Exported[o.Key]
		_, translated := t.Translated[o.Key]
		// checking why the object is only on the source, left out by design, by the translation, or made since
		switch {
		case exported && !translated && t.NotMoved != nil && t.NotMoved(o.Key) != "":
			r.NotMoved = append(r.NotMoved, Sorted{Object: o, Why: []string{t.NotMoved(o.Key)}})
		case exported && !translated:
			r.Translated = append(r.Translated, Sorted{Object: o, Why: []string{"left out by the translation"}})
		// invoking runsOnce to check if its a bare Pod that runs once, its defined below
		case translated && runsOnce(t.Translated[o.Key]):
			r.RanOnce = append(r.RanOnce, Sorted{Object: o, Why: []string{"a Pod that runs once: the translation applied it, and a finished Pod isn't read, so once it has run it is gone from the target"}})
		default:
			// not in the export, so it was made on the source after it, a real difference
			onlyA = append(onlyA, o)
		}
	}
	r.OnlyA = onlyA

	var onlyB []Object
	// sorting each object only the target has
	for _, o := range r.OnlyB {
		_, exported := t.Exported[o.Key]
		// checking if the translation added it, if so its the target's equivalent and not a difference
		if _, translated := t.Translated[o.Key]; translated && !exported {
			r.Translated = append(r.Translated, Sorted{Object: o, Why: []string{"added by the translation, the target's equivalent"}})
			continue
		}
		onlyB = append(onlyB, o)
	}
	r.OnlyB = onlyB

	// invoking sortWontWork to sort what wont work on either side, its defined below
	r.sortWontWork(t)
}

// sortWontWork sorts what wont work into what the source already had, what the translation's decisions explain, and what stays a difference
func (r *Result) sortWontWork(t Translation) {
	var wont []WontWork
	// sorting each resource that wont work on its side
	for _, ww := range r.WontWork {
		// checking if its on the source, if so it was already so before the translation, its no difference between the two
		if ww.Side == r.A.Label {
			r.OnSource = append(r.OnSource, Sorted{Object: ww.Object, Why: ww.Reasons})
			continue
		}
		// checking if the translation's decisions explain it, and the target still has it as translated, a decision holds only while thats so
		if ww.Side == r.B.Label && t.Explain != nil && !changedOnTarget(r.Changed, ww.Object.Key) {
			// checking if the object is in the translation
			if m, ok := t.Translated[ww.Object.Key]; ok {
				// checking if its a kept identity named only by its annotation, if so the step is the one thing to say, the annotation's own reason would say its Pods get no credentials, and the translation gave them some
				if t.Kept != nil && capability.OnlyIdentity(ww.Reasons) {
					// checking if the decision keeps its identity, if so the step goes to Decided
					if why := t.Kept(m); why != "" {
						r.Decided = append(r.Decided, Sorted{Object: ww.Object, Why: []string{why}})
						continue
					}
				}
				// checking if a decision explains it, if so it goes to Decided with its reasons
				if why := t.Explain(m); why != "" {
					r.Decided = append(r.Decided, Sorted{Object: ww.Object, Why: append([]string{why}, ww.Reasons...)})
					continue
				}
			}
		}
		wont = append(wont, ww)
	}
	r.WontWork = wont
}

// changedOnTarget tells if a resource still has a real difference after sorting, so a decision about it no longer holds
func changedOnTarget(changed []Change, k Key) bool {
	// looking for the resource among the ones still changed
	for _, c := range changed {
		// checking if its this resource and a real field still differs
		if c.A.Key == k && len(c.Fields) > 0 {
			return true
		}
	}
	return false
}

// what sortField finds a field is
const (
	sortedReal = iota
	sortedTranslated
)

// sortField tells if a differing field was changed by the translation or is real, and why when its real
// decisions explain no field, a decided object the target still has as translated doesnt differ, and one it changed differs for real
func (t Translation) sortField(c Change, f Field, e, tr any) (int, string) {
	ev, eok := at(e, f.Keys)
	tv, tok := at(tr, f.Keys)
	have := e != nil && tr != nil && len(f.Keys) > 0
	// checking which way the field differs, against the exported and translated versions
	switch {
	// the source is as exported, the target as translated, and the translation changed it
	case have && same(f.A, ev, eok) && same(f.B, tv, tok) && (eok != tok || !reflect.DeepEqual(ev, tv)):
		return sortedTranslated, ""
	// the source changed since the export, the translation never saw it
	case have && !same(f.A, ev, eok):
		return sortedReal, "changed on the source after the export it was translated from: export and translate again, or make the same change on the target"
	// a claim follows its class, a translated class gives it a new provisioner, and the target's controller writes what follows from that
	case c.A.Key.Kind == "PersistentVolumeClaim" && c.A.Key.Group == "" && (t.classTranslated(e) || noClass(e)):
		return sortedTranslated, ""
	}
	// a decision never explains a field the target changed, it holds only while the target is as the translation made it, so this is real
	// checking if both versions were there to compare, if so the reason says the target moved from the translation
	if have {
		return sortedReal, "differs on the target from the translation: changed there since, or never applied"
	}
	return sortedReal, ""
}

// classTranslated tells if a claim's StorageClass is one the translation changed
func (t Translation) classTranslated(claim any) bool {
	cls, ok := mapKey(claim, "spec", "storageClassName")
	name, _ := cls.(string)
	// checking if the claim names a class, without one the translation couldnt have changed it
	if !ok || name == "" {
		return false
	}
	k := Key{Group: "storage.k8s.io", Kind: "StorageClass", Name: name}
	e, eok := t.Exported[k]
	tr, tok := t.Translated[k]
	return eok && tok && !reflect.DeepEqual(WithoutTranslationMark(e), WithoutTranslationMark(tr))
}

// noClass tells if a claim names no StorageClass, so it lands on each cluster's default, which differs from platform to platform as a translation expects
func noClass(claim any) bool {
	// checking if theres no claim at all, if so it doesnt count as naming no class
	if claim == nil {
		return false
	}
	cls, ok := mapKey(claim, "spec", "storageClassName")
	name, _ := cls.(string)
	return !ok || name == ""
}

// same tells if a field's value matches another's, a missing value matching only an absent one
func same(a, b any, present bool) bool {
	// checking if the value was missing, if so it matches only nil
	if !present {
		return a == nil
	}
	return reflect.DeepEqual(a, b)
}

// at reads the value a field's managedFields-style keys lead to, "f:spec" a map key, "n:web" the list item named web, "v:\"get\"" the string get of a set, "i:0" an index
func at(v any, keys []string) (any, bool) {
	// walking the keys one level at a time
	for _, k := range keys {
		// checking which kind of key it is by its prefix
		switch {
		case strings.HasPrefix(k, "f:"):
			m, ok := v.(map[string]any)
			// checking if its a map, a map key leads nowhere in anything else
			if !ok {
				return nil, false
			}
			// checking if the map has the key
			if v, ok = m[k[2:]]; !ok {
				return nil, false
			}
		case strings.HasPrefix(k, "n:"):
			l, ok := v.([]any)
			// checking if its a list, a named item leads nowhere in anything else
			if !ok {
				return nil, false
			}
			item, ok := byName(l)[k[2:]]
			// checking if the list has an item with that name
			if !ok {
				return nil, false
			}
			v = item
		case strings.HasPrefix(k, "v:"):
			l, ok := v.([]any)
			want, err := strconv.Unquote(k[2:])
			// checking its a list and the value is a quoted string
			if !ok || err != nil || !slices.Contains(l, any(want)) {
				return nil, false
			}
			v = want
		case strings.HasPrefix(k, "i:"):
			l, ok := v.([]any)
			i, err := strconv.Atoi(k[2:])
			// checking its a list and the index is a number inside it
			if !ok || err != nil || i < 0 || i >= len(l) {
				return nil, false
			}
			v = l[i]
		default:
			return nil, false
		}
	}
	return v, true
}

// appendOnce adds a reason once
func appendOnce(l []string, s string) []string {
	// looking for the reason among the ones there
	for _, x := range l {
		// checking if the reason is already there
		if x == s {
			return l
		}
	}
	return append(l, s)
}

// Plain turns an object into JSON as encoding/json decodes it, numbers as float64, the way diff reads every manifest
func Plain(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("reading the translation's object: %w", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// runsOnce takes a manifest and tells if its a Pod with no controller that doesnt restart, one that finishes and is then not read
func runsOnce(m any) bool {
	o, _ := m.(map[string]any)
	// checking if its a Pod
	if o["kind"] != "Pod" {
		return false
	}
	// checking if a controller owns it, if so its the controller's to recreate
	if md, _ := o["metadata"].(map[string]any); md != nil {
		for _, ref := range asSlice(md["ownerReferences"]) {
			if r, _ := ref.(map[string]any); r != nil && r["controller"] == true {
				return false
			}
		}
	}
	spec, _ := o["spec"].(map[string]any)
	policy, _ := spec["restartPolicy"].(string)
	return policy == "Never" || policy == "OnFailure"
}

// asSlice takes a value and gives it back as a slice, nil when it isnt one
func asSlice(v any) []any {
	l, _ := v.([]any)
	return l
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
