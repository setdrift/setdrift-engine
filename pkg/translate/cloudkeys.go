// drops or reports every other platform's cloud key the key tables know, after the kind handlers and placement have had their turn
// a key nothing on the target reads is removed with a note, one in a place it cant be removed from is said, so none is carried over silently
// a label a selector anywhere in the export selects on is never removed, its kept and said, so no selector stops matching

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// removable are the locations whose keys sit in a map of their own, an annotation or a label, so a key there can go on its own
var removable = []string{"annotation", "label", "pod-annotation", "pod-label"}

// selectable are the locations whose keys a selector can select on, a label on an object or its Pod template
var selectable = []string{"label", "pod-label"}

// handledElsewhere are the locations translate already acts on, the object's kind and the node keys placement rewrites
var handledElsewhere = []string{"api-group", "node-key"}

// cloudKeys takes one object's patch and adds what the key tables say about the keys left on it, and gives back its notes
// the notes are added once every object is through, so one object's note never reads as acting on the same key on another
func (t *translator) cloudKeys(p *Patch, ref string, o *unstructured.Unstructured) (notes []string) {
	gvk := o.GroupVersionKind()
	obj := capability.Object{Ref: ref, Group: gvk.Group, Kind: gvk.Kind, Content: o.Object}
	gone := map[string][]string{}
	var said, selected, leftover, defaults []string
	// invoking Findings for every cloud key on the object, its defined in pkg/capability/keys.go
	for _, f := range t.m.Findings(obj, t.defined) {
		l := f.Location
		// checking if the key is another platform's only and nothing has acted on it yet, if not its left alone
		if !t.foreign(f.Owners) || slices.Contains(handledElsewhere, l.Name) || t.touched(p, ref, f) {
			continue
		}
		// checking if its a class the target profile's map keeps, if so the target has a class by the name and the claims keep it, in every mode, so its not said as one to set by hand
		if l.Name == "storage-class" && t.profile != nil && t.profile.Map.StorageClasses[f.Key] == targetprofile.Keep {
			continue
		}
		key := fmt.Sprintf("%s %s (%s's)", l.What, f.Key, names(t.m, f.Owners))
		// checking if the identity translation owns the key, if so its that mapping's to keep or change, and said only when the translation keeps or maps no identity to use it
		if slices.ContainsFunc(t.m.Locations.TranslateLeaves, func(pre string) bool { return strings.HasPrefix(f.Key, pre) }) {
			if len(t.kept) == 0 && len(t.idTo) == 0 {
				leftover = append(leftover, key)
			}
			continue
		}
		// checking if a selector anywhere in the export selects on the label, if so its kept, removing it would stop the selector matching
		if by := t.selected[f.Key]; len(by) > 0 && slices.Contains(selectable, l.Name) {
			selected = append(selected, fmt.Sprintf("%s, %s selects on it", key, someOf(by)))
			continue
		}
		if slices.Contains(removable, l.Name) && f.Pointer != "" {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: f.Pointer})
			gone[l.What] = append(gone[l.What], f.Key)
			// invoking keyDefault for what the source's code did with it, where its docs say otherwise, its defined below
			if d := t.keyDefault(f.Owners, f.Key); d != "" {
				defaults = append(defaults, d)
			}
			t.r.KeysRemoved++
			continue
		}
		said = append(said, key)
	}
	for _, what := range slices.Sorted(maps.Keys(gone)) {
		p.Why = append(p.Why, fmt.Sprintf("%s %s removed: another platform's, no %s component reads it", what, strings.Join(gone[what], ", "), t.tgt.Name))
	}
	p.Why = append(p.Why, defaults...)
	if len(said) > 0 {
		notes = append(notes, fmt.Sprintf("%s: %s, kept as written, no %s component reads it, set its equivalent by hand", ref, strings.Join(said, ", "), t.tgt.Name))
	}
	if len(selected) > 0 {
		notes = append(notes, fmt.Sprintf("%s: %s, kept as written so the selector still matches, no other %s component acts on it, set its equivalent by hand", ref, strings.Join(selected, "; "), t.tgt.Name))
	}
	if len(leftover) > 0 {
		notes = append(notes, fmt.Sprintf("%s: %s, kept as written, this translation keeps no cloud identity and maps none, so no %s component reads it, set its equivalent by hand", ref, strings.Join(leftover, ", "), t.tgt.Name))
	}
	return notes
}

// keyDefault takes a key's owners and the key and gives back what the first owner's code does with it where its docs say otherwise, as a sentence naming the key, empty when none lists it
func (t *translator) keyDefault(owners []platform.Distribution, k string) string {
	for _, d := range owners {
		if def := t.m.For(d).KeyDefault(k); def != "" {
			return fmt.Sprintf("%s on %s: %s, set the target to what the source had", k, names(t.m, []platform.Distribution{d}), def)
		}
	}
	return ""
}

// touched tells if the patch already acts on a key, an op at its path or the value that confirmed its owner, like a class translate moved to the target's provisioner, whose name is then no other platform's
// a key with a path is acted on only by an op there, never by a reason that names the same text, so a finalizer's reason never hides a label of the same name
// a key inside a list, like a finalizer, has no path of its own, so a reason on this object naming it at its place counts, its location's word then the whole key
func (t *translator) touched(p *Patch, ref string, f capability.Finding) bool {
	at := func(ptr string) bool {
		return ptr != "" && slices.ContainsFunc(p.Ops, func(op Op) bool { return op.Path == ptr || strings.HasPrefix(ptr, op.Path+"/") })
	}
	if at(f.Pointer) || at(f.Confirmed) {
		return true
	}
	if p.Delete {
		return true
	}
	if f.Pointer != "" {
		return false
	}
	named := func(s string) bool { return namesAt(s, f.Location.What, f.Key) }
	return slices.ContainsFunc(p.Why, named) ||
		slices.ContainsFunc(t.r.Notes, func(n string) bool { return strings.HasPrefix(n, ref+": ") && named(n) })
}

// namesAt tells if a reason names a key at its place, the location's word then the key, each whole, like "finalizer a.io/b" but not "finalizer a.io/b-c"
func namesAt(s, what, key string) bool {
	word := what + " " + key
	for i := 0; ; {
		j := strings.Index(s[i:], word)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(word)
		if (start == 0 || !keyChar(s[start-1])) && (end == len(s) || !keyChar(s[end])) {
			return true
		}
		i = start + 1
	}
}

// keyChar tells if a byte can sit inside a key, so a match running into one is part of a longer key
func keyChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("._/-~{}", c) >= 0
}

// definedNames takes the export's objects and gives back their names by group/Kind
func definedNames(objs []*unstructured.Unstructured) capability.Defined {
	in := make([]capability.Object, len(objs))
	for i, o := range objs {
		gvk := o.GroupVersionKind()
		in[i] = capability.Object{Group: gvk.Group, Kind: gvk.Kind, Content: o.Object}
	}
	// invoking DefinedIn for the names, its defined in pkg/capability/keys.go
	return capability.DefinedIn(in)
}

// selectedLabels takes the export's objects and gives back every label key a selector in them selects on, with the objects whose selectors do
// its read across the whole export, not per object or namespace, since a Service in one file selects Pods in another and a namespaceSelector reaches every namespace
func selectedLabels(objs []*unstructured.Unstructured) map[string][]string {
	out := map[string][]string{}
	for _, o := range objs {
		ref := strings.TrimPrefix(o.GetKind()+" "+qualified(o), " ")
		add := func(k string) {
			k = selectorKey(k)
			if !slices.Contains(out[k], ref) {
				out[k] = append(out[k], ref)
			}
		}
		// invoking selectorKeys for the keys of every selector in the object, its defined below
		selectorKeys(o.Object, "", add)
		// checking if its a Calico resource, if so its string selectors are read too, invoking calicoSelectorKeys, its defined in calicoselectors.go
		if slices.Contains(calicoGroups, o.GroupVersionKind().Group) {
			calicoSelectorKeys(o.Object, "", add)
		}
	}
	return out
}

// selectorKeys takes part of an object and the field it sits under, and calls add with each label key a selector in it selects on, at any depth
// a label selector's matchLabels and matchExpressions keys, whatever the operator, and a plain map selector, under a field named selector or ending in Selector, like a Service's or a nodeSelector
// reading every selector-shaped field, not a list of kinds, catches custom resources too, like an Argo Rollout's selector or a Cilium policy's endpointSelector and its peers
// Calico's selectors are strings, not maps, so calicoSelectorKeys reads those
func selectorKeys(v any, field string, add func(string)) {
	switch x := v.(type) {
	case map[string]any:
		// checking if its a plain map selector, every value a string, if so its keys are labels
		if (field == "selector" || strings.HasSuffix(field, "Selector")) && plainSelector(x) {
			for k := range x {
				add(k)
			}
			return
		}
		for k, c := range x {
			switch k {
			case "matchLabels":
				m, _ := c.(map[string]any)
				for lk := range m {
					add(lk)
				}
			case "matchExpressions":
				l, _ := c.([]any)
				// going through each expression, In, NotIn, Exists and DoesNotExist all name their label by key
				for _, e := range l {
					em, _ := e.(map[string]any)
					if key, ok := em["key"].(string); ok && key != "" {
						add(key)
					}
				}
			default:
				selectorKeys(c, k, add)
			}
		}
	case []any:
		for _, c := range x {
			selectorKeys(c, field, add)
		}
	}
}

// plainSelector tells if a map is a selector written as a plain map of labels, every value a string, like a Service's spec.selector
func plainSelector(m map[string]any) bool {
	if len(m) == 0 {
		return false
	}
	for _, v := range m {
		if _, ok := v.(string); !ok {
			return false
		}
	}
	return true
}

// selectorKey takes a key as a selector names it and gives back the label key it means
// a Cilium selector can name a label with its source, like k8s:app, and a Namespace's label as io.cilium.k8s.namespace.labels.<key>
func selectorKey(k string) string {
	if src, rest, ok := strings.Cut(k, ":"); ok && slices.Contains([]string{"k8s", "any", "container", "reserved", "unspec"}, src) {
		k = rest
	}
	return strings.TrimPrefix(k, "io.cilium.k8s.namespace.labels.")
}

// someOf names up to three objects, and how many more there are, for a note
func someOf(refs []string) string {
	if len(refs) <= 3 {
		return strings.Join(refs, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(refs[:3], ", "), len(refs)-3)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
