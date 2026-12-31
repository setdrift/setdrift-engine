// handles the workloads whose env values the export moved into a Secret, see pkg/emit/kustomize/movesecrets.go
// the export's env var has valueFrom and no value, and a server-side apply leaves a field another manager owns, so on the cluster the values came from the live value would stay beside valueFrom and the apply be rejected
// the dry-run sends an empty value with each valueFrom so it clears the live one, and a workload that differs only by the moved values counts as explained

package verify

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	sdiff "setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// containerLists are the lists of a Pod spec that hold containers with env vars
var containerLists = []string{"containers", "initContainers", "ephemeralContainers"}

// movedItem matches a command or args item the export pointed at an env var read from its Secret, like $(SETDRIFT_ARGS_0)
var movedItem = regexp.MustCompile(`^\$\((SETDRIFT_(?:COMMAND|ARGS)_\d+)\)$`)

// podSpec takes an object and gives back its Pod spec, not a copy, nil for a kind without one or an object without it
func podSpec(o map[string]any, group, kind string) map[string]any {
	path, ok := redact.PodSpec(group, kind)
	// checking if its a kind with a Pod spec
	if !ok {
		return nil
	}
	var cur any = o
	// going down the path to the spec itself
	for _, k := range strings.Split(path, ".") {
		m, _ := cur.(map[string]any)
		cur = m[k]
	}
	m, _ := cur.(map[string]any)
	return m
}

// eachContainer takes a Pod spec and calls f with each container's list, name and map
func eachContainer(spec map[string]any, f func(list, name string, c map[string]any)) {
	// going through each list of containers
	for _, list := range containerLists {
		items, _ := spec[list].([]any)
		// going through the list's containers
		for _, item := range items {
			// checking if its a container map, if so f is called with it
			if c, _ := item.(map[string]any); c != nil {
				name, _ := c["name"].(string)
				f(list, name, c)
			}
		}
	}
}

// clearingValues takes an object the dry-run applies and gives back a copy where each env var reading valueFrom also sends an empty value, or obj itself when none does
// the forced apply then owns value and clears it, as applying the export to a new cluster would leave it, instead of keeping the live value another manager owns
func clearingValues(obj *unstructured.Unstructured) *unstructured.Unstructured {
	gvk := obj.GroupVersionKind()
	out := obj.DeepCopy()
	spec := podSpec(out.Object, gvk.Group, gvk.Kind)
	// checking if the object has a Pod spec
	if spec == nil {
		return obj
	}
	changed := false
	// going through each container's env vars
	eachContainer(spec, func(_, _ string, c map[string]any) {
		env, _ := c["env"].([]any)
		for _, e := range env {
			ev, _ := e.(map[string]any)
			// checking if it reads valueFrom and sends no value, if so an empty one is sent
			if _, hasValue := ev["value"]; ev != nil && ev["valueFrom"] != nil && !hasValue {
				ev["value"] = ""
				changed = true
			}
		}
	})
	// checking if any env var was given an empty value
	if !changed {
		return obj
	}
	return out
}

// movedValues is where an export object reads the values it moved into its Secret, by container list and name
type movedValues struct {
	// env are the env var names read from the Secret, each with the key it reads
	env map[string]map[string]string
	// items are the command and args items pointed at those env vars, by field and index, each with the env var it reads
	items map[string]map[string]string
	// count is how many values moved
	count int
}

// key takes a container's list and name and gives back the key movedValues uses for it
func key(list, name string) string { return list + "/" + name }

// moved takes an export object and gives back the values it reads from the Secret the export made from them, and that Secret's name, a count of zero when it reads none
func moved(obj *unstructured.Unstructured) (movedValues, string) {
	gvk := obj.GroupVersionKind()
	secret := redact.MovedSecretName(gvk.Kind, obj.GetName())
	mv := movedValues{env: map[string]map[string]string{}, items: map[string]map[string]string{}}
	spec := podSpec(obj.DeepCopy().Object, gvk.Group, gvk.Kind)
	// checking if the object has a Pod spec
	if spec == nil {
		return mv, secret
	}
	// going through each container, collecting its env vars and items read from the Secret
	eachContainer(spec, func(list, name string, c map[string]any) {
		k := key(list, name)
		mv.env[k], mv.items[k] = map[string]string{}, map[string]string{}
		env, _ := c["env"].([]any)
		for _, e := range env {
			ev, _ := e.(map[string]any)
			ref, _, _ := unstructured.NestedString(ev, "valueFrom", "secretKeyRef", "name")
			// checking if it reads the moved Secret
			if ref != secret {
				continue
			}
			n, _ := ev["name"].(string)
			mv.env[k][n], _, _ = unstructured.NestedString(ev, "valueFrom", "secretKeyRef", "key")
		}
		// going through the command and args items, collecting the ones pointed at a moved env var
		for _, field := range []string{"command", "args"} {
			items, _ := c[field].([]any)
			for i, item := range items {
				s, _ := item.(string)
				// checking if its a moved item
				if m := movedItem.FindStringSubmatch(s); m != nil && hasKey(mv.env[k], m[1]) {
					mv.items[k][fmt.Sprintf("%s.%d", field, i)] = m[1]
					mv.count++
				}
			}
		}
		// counting the moved env vars no item points at, an item's env var counts with the item, whatever its name
		for n := range mv.env[k] {
			if !pointedAt(mv.items[k], n) {
				mv.count++
			}
		}
	})
	return mv, secret
}

// pointedAt takes a container's moved items and an env var name, and tells if an item points at that env var
// an env var is an item's only when an item points at it, never by its name, so a user's own named like SETDRIFT_ARGS_0 is a moved value
func pointedAt(items map[string]string, n string) bool {
	for _, v := range items {
		if v == n {
			return true
		}
	}
	return false
}

// hasKey tells if m has the key k
func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

// liveHoldsMoved takes the live object, its kind, the moved values and the Secret the export made, and tells if the live side holds each moved value where the export read it
// a moved env var must be on the live side, holding a value the redactor takes for a secret or reading exactly the Secret's key the export wrote
// a moved item must be there too, holding a value the redactor takes for a secret or pointing at a live env var that reads exactly that key
// an env var thats missing, read from another Secret, or an item now holding another flag, is a difference the move doesnt explain
func liveHoldsMoved(live map[string]any, group, kind string, mv movedValues, secret string) bool {
	// invoking redact.Object on a copy, its defined in pkg/redact/redact.go, so a literal the export moved reads as the redactor's placeholder
	o := resource.New(&unstructured.Unstructured{Object: runtime.DeepCopyJSON(live)})
	redact.Object(o)
	spec := podSpec(o.Object, group, kind)
	ctrs := map[string]map[string]any{}
	// checking if the live object has a Pod spec, if so its containers are kept by list and name
	if spec != nil {
		eachContainer(spec, func(list, name string, c map[string]any) { ctrs[key(list, name)] = c })
	}
	// reads tells if an env var of the container reads exactly the moved Secret's key, or holds a secret value when literal is true
	reads := func(c map[string]any, n, k string, literal bool) bool {
		env, _ := c["env"].([]any)
		// going through the env vars by that name
		for _, e := range env {
			ev, _ := e.(map[string]any)
			if ev == nil || ev["name"] != n {
				continue
			}
			ref, _ := ev["valueFrom"].(map[string]any)
			name, _, _ := unstructured.NestedString(ref, "secretKeyRef", "name")
			got, hasKey, _ := unstructured.NestedString(ref, "secretKeyRef", "key")
			v, isString := ev["value"].(string)
			return (len(ref) == 1 && name == secret && hasKey && got == k) || (literal && ref == nil && isString && strings.Contains(v, redact.Placeholder))
		}
		return false
	}
	// going through the containers the export moved values from
	for k, env := range mv.env {
		// checking if the export moved anything from this container
		if len(env) == 0 {
			continue
		}
		c := ctrs[k]
		// checking if the live side has the container
		if c == nil {
			return false
		}
		// going through the moved env vars, those for an item are checked with the item
		for n, sk := range env {
			if !pointedAt(mv.items[k], n) && !reads(c, n, sk, true) {
				return false
			}
		}
		// going through the moved items
		for pos, n := range mv.items[k] {
			field, idx, _ := strings.Cut(pos, ".")
			i, _ := strconv.Atoi(idx)
			items, _ := c[field].([]any)
			// checking if the live side has the item
			if i >= len(items) {
				return false
			}
			s, _ := items[i].(string)
			// checking if it holds a secret value, or points at an env var reading exactly the key
			if !strings.Contains(s, redact.Placeholder) && (s != "$("+n+")" || !reads(c, n, env[n], false)) {
				return false
			}
		}
	}
	return true
}

// withoutMoved takes an object, its kind and the moved values, and gives back a comparable copy without them and without generation
// each moved env var is dropped and each moved item emptied, on the live side they hold the values themselves
func withoutMoved(o map[string]any, group, kind string, mv movedValues) map[string]any {
	c := applyComparable(o)
	unstructured.RemoveNestedField(c, "metadata", "generation")
	spec := podSpec(c, group, kind)
	// checking if the object has a Pod spec
	if spec == nil {
		return c
	}
	// going through each container, dropping its moved env vars and emptying its moved items
	eachContainer(spec, func(list, name string, ctr map[string]any) {
		k := key(list, name)
		env, _ := ctr["env"].([]any)
		var kept []any
		for _, e := range env {
			ev, _ := e.(map[string]any)
			n, _ := ev["name"].(string)
			// checking if its a moved env var, if so its dropped
			if !hasKey(mv.env[k], n) {
				kept = append(kept, e)
			}
		}
		// checking if any env var is left, if not the list goes, as the other side may have none
		if len(kept) == 0 {
			delete(ctr, "env")
		} else {
			ctr["env"] = kept
		}
		for _, field := range []string{"command", "args"} {
			items, _ := ctr[field].([]any)
			for i := range items {
				// checking if its a moved item, if so its emptied
				if hasKey(mv.items[k], fmt.Sprintf("%s.%d", field, i)) {
					items[i] = ""
				}
			}
		}
	})
	return c
}

// movedOnly takes the export object, the live one, the dry-run's result and the Secrets the export made, as namespace/name, and explains a difference in nothing but the values the export moved into a Secret, empty when more differs
// a Secret by the moved name the export didnt make is the cluster's own, and reading it explains nothing
func movedOnly(obj, live, result *unstructured.Unstructured, made []string) string {
	mv, secret := moved(obj)
	// checking if the object reads any moved value, and the export made that Secret
	if mv.count == 0 || !slices.Contains(made, obj.GetNamespace()+"/"+secret) {
		return ""
	}
	gvk := obj.GroupVersionKind()
	// invoking liveHoldsMoved to check the live side holds each moved value where the export read it, its defined above
	if !liveHoldsMoved(live.Object, gvk.Group, gvk.Kind, mv, secret) {
		return ""
	}
	// invoking withoutMoved on both sides and checking if anything else differs, sdiff.Fields is defined in pkg/diff/diff.go
	if len(sdiff.Fields(withoutMoved(live.Object, gvk.Group, gvk.Kind, mv), withoutMoved(result.Object, gvk.Group, gvk.Kind, mv))) > 0 {
		return ""
	}
	values, them := "values", "them"
	// checking if only one value moved
	if mv.count == 1 {
		values, them = "value", "it"
	}
	return fmt.Sprintf("the export reads %d secret %s from Secret %s, which it made from %s and wrote to redacted/ to be filled as RESTORE.md says", mv.count, values, secret, them)
}

// movedHint takes the export object, the live one, the dry-run's result and the Secrets the export made, and gives a hint for a difference only in values read from a Secret by the moved name when the export has no list of them, empty otherwise
// an export from an earlier version has no list, nil, so the difference isnt explained, and exporting again with this version records them
// an export with an empty list made no Secret, so the one read is the cluster's own, and exporting again wouldnt change that
func movedHint(obj, live, result *unstructured.Unstructured, made []string) string {
	// checking if the export has a list, even an empty one, if so movedOnly judged it already
	if made != nil {
		return ""
	}
	_, secret := moved(obj)
	ref := obj.GetNamespace() + "/" + secret
	// invoking movedOnly as if the export had listed that Secret, its defined above, checking if only its values differ
	if movedOnly(obj, live, result, []string{ref}) == "" {
		return ""
	}
	return fmt.Sprintf("only the values read from Secret %s differ, but the export doesn't say it made that Secret (export again with this version to record it)", secret)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
