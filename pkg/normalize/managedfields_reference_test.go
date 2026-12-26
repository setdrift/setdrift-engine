// checks that pruneControllerFields gives the same results as the earlier version, which checked each path against every path a user owns

package normalize

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/value"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// pruneControllerFieldsReference is the earlier pruneControllerFields, kept to compare results with
func pruneControllerFieldsReference(o *resource.Object, controllers map[string]bool) {
	entries := o.GetManagedFields()
	// checking if the object has no managedFields, if so theres no way to tell who owns what
	if len(entries) == 0 {
		return
	}
	// the controller managers that wrote fields, and the fields controllers and users own
	managers := map[string]bool{}
	controller, user := fieldpath.NewSet(), fieldpath.NewSet()
	// going through each managedFields entry to add its fields to the controller set or the user set
	for _, e := range entries {
		// invoking kube.FieldSet to read the entry's fields, its defined in internal/kube/kube.go
		s, err := kube.FieldSet(e)
		// checking if the entry couldnt be read, if so the object is left as it is, an unreadable entry might own any field
		if err != nil {
			return
		}
		// checking if the entry has no fields, if so its skipped
		if s == nil {
			continue
		}
		// checking if the entry's manager is a controller, if so its fields go in the controller set, otherwise in the user set
		if controllers[e.Manager] {
			controller = controller.Union(s)
			managers[e.Manager] = true
		} else {
			user = user.Union(s)
		}
	}
	// checking if no user owns any field, a safety net for when cluster components wrote every field
	// then the cluster created the object, like an unknown generated object, and pruning would leave an empty invalid shell, so its kept as is
	if user.Empty() {
		// checking if controllers did write fields, if so invoking controllerCreated to say the object was kept as is, its defined below
		if !controller.Empty() {
			controllerCreated(o, managers)
		}
		return
	}

	// collecting every path a user owns
	var userPaths, userLeaves []fieldpath.Path
	user.Iterate(func(p fieldpath.Path) { userPaths = append(userPaths, p.Copy()) })
	// an empty leaf the user owns counts as the user setting everything in it
	user.Leaves().Iterate(func(p fieldpath.Path) { userLeaves = append(userLeaves, p.Copy()) })

	// userUnder takes a path and tells if a user owns it or anything under it
	userUnder := func(p fieldpath.Path) bool {
		// checking each user path for one at or under p, hasPrefix is defined below
		for _, up := range userPaths {
			// checking if this user path is at or under p
			if hasPrefix(up, p) {
				return true
			}
		}
		return false
	}

	var removed []fieldpath.Path
	// going through each leaf only a controller owns, to remove it or the list item it belongs to
	controller.Difference(user).Leaves().Iterate(func(leaf fieldpath.Path) {
		// invoking liftToItem to remove an entire list item when a controller owns all of it, its defined below
		p := liftToItem(leaf, controller, userUnder)
		// checking if a user owns something under p, if so it stays
		if userUnder(p) {
			return
		}
		// checking if p is inside a value a user set in full, if so it stays
		for _, ul := range userLeaves {
			// checking if p is inside this value, if so it stays
			if hasPrefix(p, ul) {
				return
			}
		}
		// invoking keyField to check if p is a list item's key field, removing one alone would leave an item no one can address, its defined below
		if keyField(p) {
			return
		}
		// going through the list items already removed
		for _, r := range removed {
			// checking if p is inside this removed item, if so its gone already
			if hasPrefix(p, r) {
				return
			}
		}
		// invoking removePath to delete p from the object, and remembering it when something was removed, its defined below
		if removePathReference(o.Object, p) {
			removed = append(removed, p.Copy())
		}
	})
}

// removePathReference is the earlier removePath, it deletes the field or list item p names from obj, and any map or list it leaves empty, and tells if something was removed
func removePathReference(obj map[string]any, p fieldpath.Path) bool {
	// checking if p is empty or doesnt start with a field name, if so it cant name anything in an object
	if len(p) == 0 || p[0].FieldName == nil {
		return false
	}
	// invoking removeInReference to walk down and remove it, its defined below
	return removeInReference(obj, p)
}

// removeInReference removes p from node, which must be a map when p names a field and a list when it names a list item, and tells if something was removed
// it calls itself to walk down the path, dropping the maps it leaves empty on the way back
func removeInReference(node any, p fieldpath.Path) bool {
	pe := p[0]
	// checking if node is a map or a list, anything else cant hold p
	switch n := node.(type) {
	case map[string]any:
		// checking if the element isnt a field name, if so it cant name anything in a map
		if pe.FieldName == nil {
			return false
		}
		c, ok := n[*pe.FieldName]
		// checking if the field is missing, if so it gives back false
		if !ok {
			return false
		}
		// checking if this is the last element, if so the field itself goes
		if len(p) == 1 {
			delete(n, *pe.FieldName)
			return true
		}
		// checking if the field is a list and p names one of its items, if so the item is removed by rewriting the slice in its map
		if list, ok := c.([]any); ok && len(p) == 2 {
			// invoking listIndexReference to find the item, its defined below
			i := listIndexReference(list, p[1])
			// checking if the item isnt in the list, if so it gives back false
			if i < 0 {
				return false
			}
			// cutting the item out into a new slice, the capacity of i makes append copy
			list = append(list[:i:i], list[i+1:]...)
			// checking if the list is left empty, if so the field goes too
			if len(list) == 0 {
				delete(n, *pe.FieldName)
			} else {
				n[*pe.FieldName] = list
			}
			return true
		}
		// invoking removeInReference again one level down, if it removed no field there this level stays as it was
		if !removeInReference(c, p[1:]) {
			return false
		}
		// invoking empty to check if the field was left empty, if so it goes too, its defined below
		if emptyReference(n[*pe.FieldName]) {
			delete(n, *pe.FieldName)
		}
		return true
	case []any:
		// invoking listIndexReference to find the item p names, its defined below
		i := listIndexReference(n, pe)
		// checking if the item isnt there, or p ends at it, an entire item inside a nested list isnt removed here
		if i < 0 || len(p) == 1 {
			return false
		}
		// invoking removeInReference again inside the item
		return removeInReference(n[i], p[1:])
	}
	return false
}

// listIndexReference takes a list and a path element and finds the list item pe names, by key fields, by value or by index, and gives back its index or -1 when its not there
func listIndexReference(list []any, pe fieldpath.PathElement) int {
	// checking which way pe names the item
	switch {
	case pe.Key != nil:
		// going through the items for the one whose key fields all match
		for i, item := range list {
			m, ok := item.(map[string]any)
			// checking if the item isnt a map, if so it has no key fields
			if !ok {
				continue
			}
			match := true
			// comparing each key field with the item's value for it
			for _, f := range *pe.Key {
				v, ok := m[f.Name]
				// checking if the item lacks the key field or has another value, if so its not the one
				if !ok || !value.Equals(value.NewValueInterface(v), f.Value) {
					match = false
					break
				}
			}
			// checking if every key field matched
			if match {
				return i
			}
		}
	case pe.Value != nil:
		// going through the items for the one equal to the value
		for i, item := range list {
			// checking if this item equals the value, if so its index is the answer
			if value.Equals(value.NewValueInterface(item), *pe.Value) {
				return i
			}
		}
	case pe.Index != nil:
		// checking if the index is inside the list
		if *pe.Index >= 0 && *pe.Index < len(list) {
			return *pe.Index
		}
	}
	return -1
}

// emptyReference takes a value and tells if its a map or list with no entries, so removeInReference can drop what a removal left empty
func emptyReference(v any) bool {
	// checking if v is a map or a list, anything else doesnt count as empty
	switch n := v.(type) {
	case map[string]any:
		return len(n) == 0
	case []any:
		return len(n) == 0
	}
	return false
}

// randomTree takes a source of randomness, a path and a depth and gives back a random map for an object, adding each path in it to paths
// fields hold scalars, maps, lists of items keyed by name, or lists of string or number values
func randomTree(r *rand.Rand, prefix fieldpath.Path, depth int, paths *[]fieldpath.Path) map[string]any {
	m := map[string]any{}
	for f := range 1 + r.IntN(4) {
		name := fmt.Sprintf("f%d", f)
		p := append(prefix.Copy(), fieldpath.PathElement{FieldName: &name})
		*paths = append(*paths, p)
		kind := r.IntN(5)
		// checking if the tree is deep enough, if so only scalars go here
		if depth >= 3 {
			kind = 0
		}
		switch kind {
		case 0:
			m[name] = fmt.Sprintf("v%d", r.IntN(3))
		case 1:
			m[name] = randomTree(r, p, depth+1, paths)
		case 2:
			var items []any
			for range 1 + r.IntN(4) {
				// keys sometimes repeat, so the first matching item is the one found
				key := fmt.Sprintf("k%d", r.IntN(3))
				ip := append(p.Copy(), fieldpath.PathElement{Key: fieldpath.KeyByFields("name", key)})
				*paths = append(*paths, ip, append(ip.Copy(), fieldpath.PathElement{FieldName: ptr("name")}))
				item := randomTree(r, ip, depth+1, paths)
				item["name"] = key
				items = append(items, item)
			}
			m[name] = items
		case 3:
			var values []any
			for range 1 + r.IntN(4) {
				// values sometimes repeat too
				v := fmt.Sprintf("s%d", r.IntN(3))
				*paths = append(*paths, append(p.Copy(), fieldpath.PathElement{Value: ptr(value.NewValueInterface(v))}))
				values = append(values, v)
			}
			m[name] = values
		case 4:
			// numbers, where an int and a float can be equal
			var values []any
			for range 1 + r.IntN(4) {
				v := []any{int64(1), int64(2), 2.5, float64(3)}[r.IntN(4)]
				*paths = append(*paths, append(p.Copy(), fieldpath.PathElement{Value: ptr(value.NewValueInterface(v))}))
				values = append(values, v)
			}
			m[name] = values
		}
	}
	return m
}

// ptr gives back a pointer to v
func ptr[T any](v T) *T { return &v }

// randomObject takes a source of randomness and gives back an object with random fields, each owned by some random mix of controllers and users
func randomObject(t *testing.T, r *rand.Rand) *unstructured.Unstructured {
	t.Helper()
	var paths []fieldpath.Path
	spec := randomTree(r, fieldpath.MakePathOrDie("spec"), 0, &paths)
	managers := []string{"kubelet", "kube-controller-manager", "helm", "kubectl"}
	sets := make([]*fieldpath.Set, len(managers))
	for i := range sets {
		sets[i] = fieldpath.NewSet()
	}
	paths = append(paths, fieldpath.MakePathOrDie("spec"))
	// going through each path to give it to no one, one manager or two
	for _, p := range paths {
		for range r.IntN(3) {
			sets[r.IntN(len(sets))].Insert(p)
		}
	}
	var entries []metav1.ManagedFieldsEntry
	for i, s := range sets {
		// checking if the manager owns nothing, if so sometimes its left out
		if s.Empty() && r.IntN(2) == 0 {
			continue
		}
		b, err := s.ToJSON()
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, metav1.ManagedFieldsEntry{Manager: managers[i], Operation: metav1.ManagedFieldsOperationUpdate, FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(string(b))})
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop", "namespace": "acme"}, "spec": spec,
	}}
	u.SetManagedFields(entries)
	b, err := u.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	out := &unstructured.Unstructured{}
	if err := out.UnmarshalJSON(b); err != nil {
		t.Fatal(err)
	}
	return out
}

// check that pruneControllerFields keeps and removes exactly what the earlier version did, on random objects and on the benchmark's
func TestPruneControllerFieldsMatchesReference(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var objs []*unstructured.Unstructured
	for range 3000 {
		objs = append(objs, randomObject(t, r))
	}
	// the benchmark's smaller shapes too, the reference takes seconds on the larger ones
	for _, s := range []benchShape{benchShapes["typical"], benchShapes["large-user-only"], {userItems: 20, controllerItems: 1000, fields: 2, userManagers: 2, controllerManagers: 2}, {userItems: 50, controllerItems: 50, fields: 4, userManagers: 2, controllerManagers: 2}} {
		objs = append(objs, benchObject(t, s))
	}
	pruned := 0
	for i, u := range objs {
		got, want := resource.New(u.DeepCopy()), resource.New(u.DeepCopy())
		pruneControllerFields(got, defaultControllerManagers)
		pruneControllerFieldsReference(want, defaultControllerManagers)
		// checking if the objects or their findings differ
		if !reflect.DeepEqual(got.Object, want.Object) || !reflect.DeepEqual(got.Findings, want.Findings) {
			b, _ := u.MarshalJSON()
			t.Fatalf("object %d differs\ninput %s\ngot  %s\nwant %s", i, b, jsonOf(got.Object), jsonOf(want.Object))
		}
		// checking if pruning changed the object, to make sure the inputs exercise removal
		if !reflect.DeepEqual(got.Object, u.Object) {
			pruned++
		}
	}
	// checking if few objects were pruned, if so the random inputs are too weak to compare the two
	if pruned < len(objs)/4 {
		t.Fatalf("only %d of %d objects were pruned", pruned, len(objs))
	}
	t.Logf("%d of %d objects pruned", pruned, len(objs))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
