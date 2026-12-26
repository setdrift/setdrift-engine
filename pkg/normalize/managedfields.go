// removes the fields a controller wrote and no person or tool owns, since a new cluster's controllers write them again
// it reads the managedFields of each object to tell the controllers' fields from everyone else's

package normalize

import (
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/value"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// defaultControllerManagers are the field managers of Kubernetes' own components, Karpenter's and Multus', whose fields are removed when no one else owns them
// Karpenter's write its hashes and finalizers on the NodePools and node classes people define, and deletion costs on the Pods it places, see karpenter.go
// multus-daemon is the thick Multus plugin, it writes each attached Pod's k8s.v1.cni.cncf.io/network-status annotation through the status subresource,
// the IPs and MACs that Pod got on this cluster, seen on kind with Multus v4.3.2 (test/e2e/inject-multus.sh), the networks annotation the Pod asked with stays its sender's
var defaultControllerManagers = map[string]bool{
	"kube-controller-manager":  true,
	"cloud-controller-manager": true,
	"kube-scheduler":           true,
	"kubelet":                  true,
	"kube-apiserver":           true,
	"karpenter":                true,
	"karpenter-aks":            true,
	"multus-daemon":            true,
}

// pruneControllerFields takes an object and the controller managers and removes the fields only those controllers own
// fields a user also owns, or that sit under or inside what a user set, stay
func pruneControllerFields(o *resource.Object, controllers map[string]bool) {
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
		// checking if its a user's entry that, invoking kube.SetOwnsNothing, owns only bare metadata maps, if so its skipped, its defined in internal/kube/kube.go
		// like a kubectl label entry left owning a bare labels map, it would otherwise hide that controllers wrote every field, and the object would be pruned to an empty shell
		if !controllers[e.Manager] && kube.SetOwnsNothing(s, o) {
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

	// an empty leaf the user owns counts as the user setting everything in it
	userLeaves := user.Leaves()
	// userUnder takes a path and tells if a user owns it or anything under it, ownsAtOrUnder is defined below
	userUnder := func(p fieldpath.Path) bool { return ownsAtOrUnder(user, p) }

	// the list items already removed, and the pruner that removes them, newPruner is defined below
	removed := fieldpath.NewSet()
	pr := newPruner()
	// going through each leaf only a controller owns, to remove it or the list item it belongs to
	controller.Difference(user).Leaves().Iterate(func(leaf fieldpath.Path) {
		// invoking liftToItem to remove an entire list item when a controller owns all of it, its defined below
		p := liftToItem(leaf, controller, userUnder)
		// checking if a user owns something under p, if so it stays
		if userUnder(p) {
			return
		}
		// invoking hasPrefixIn to check if p is inside a value a user set in full, if so it stays, its defined below
		if hasPrefixIn(userLeaves, p) {
			return
		}
		// invoking keyField to check if p is a list item's key field, removing one alone would leave an item no one can address, its defined below
		if keyField(p) {
			return
		}
		// invoking hasPrefixIn to check if p is inside a list item already removed, if so its gone already
		if hasPrefixIn(removed, p) {
			return
		}
		// invoking removePath to delete p from the object, and remembering it when something was removed, its defined below
		if pr.removePath(o.Object, p) {
			removed.Insert(p.Copy())
		}
	})
	// invoking finish to cut the removed items out of their lists, its defined below
	pr.finish()
}

// liftToItem takes a leaf and gives back the outermost list item on the way to it that a controller owns itself, the "." entry, with no user field beneath it, otherwise the leaf
// that way the entire item is removed rather than its fields one by one, removing the key fields first would leave the rest unaddressable
func liftToItem(leaf fieldpath.Path, controller *fieldpath.Set, userUnder func(fieldpath.Path) bool) fieldpath.Path {
	// going through each element of the path, looking for list items
	for i, pe := range leaf {
		// checking if the element is a field name, if so its not a list item
		if pe.FieldName != nil {
			continue
		}
		// the path up to and including this list item
		item := leaf[:i+1]
		// checking if a controller owns the item itself and no user owns anything under it
		if controller.Has(item) && !userUnder(item) {
			return item
		}
	}
	return leaf
}

// keyField takes a path and tells if p names one of the key fields of the list item its in, like the name field of a container item keyed by name
func keyField(p fieldpath.Path) bool {
	// checking if p ends in a field name right under a keyed list item, if not it cant be a key field
	if len(p) < 2 || p[len(p)-1].FieldName == nil || p[len(p)-2].Key == nil {
		return false
	}
	// checking each of the item's key fields for the one p names
	for _, f := range *p[len(p)-2].Key {
		// checking if this key field is the one p names
		if f.Name == *p[len(p)-1].FieldName {
			return true
		}
	}
	return false
}

// controllerCreated takes an object only cluster components wrote and adds a finding saying it was exported as is, naming those managers
// namespaces are left out, the API server creates the system namespaces and a Namespace kept as is does no harm
func controllerCreated(o *resource.Object, managers map[string]bool) {
	// checking if its a Namespace, if so theres no finding, namespaceGK is defined in defaults.go
	if o.GroupVersionKind().GroupKind() == namespaceGK {
		return
	}
	names := make([]string, 0, len(managers))
	// collecting the manager names, sorted below so the finding reads the same every run
	for m := range managers {
		names = append(names, m)
	}
	sort.Strings(names)
	// invoking AddFinding to warn that the object was kept as is, its defined in pkg/resource/resource.go
	o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "CONTROLLER_CREATED",
		"every field was written by %s, so the cluster created this object; it was exported whole, not pruned. "+
			"A new cluster likely creates it again: check whether it belongs in Git", strings.Join(names, ", "))
}

// ownsAtOrUnder takes a set and a path and tells if the set holds p or a path under it
// it walks down the set along p, so the cost grows with the path's length, not the set's size
func ownsAtOrUnder(s *fieldpath.Set, p fieldpath.Path) bool {
	// checking if p is empty, if so every path is under it
	if len(p) == 0 {
		return !s.Empty()
	}
	// going down the set along each element of p but the last
	for _, pe := range p[:len(p)-1] {
		c, ok := s.Children.Get(pe)
		// checking if the set holds nothing under this element, if so it holds nothing under p
		if !ok {
			return false
		}
		s = c
	}
	last := p[len(p)-1]
	// checking if the set holds p itself
	if s.Members.Has(last) {
		return true
	}
	c, ok := s.Children.Get(last)
	// checking if the set holds anything under p
	return ok && !c.Empty()
}

// hasPrefixIn takes a set and a path and tells if the set holds p or a path p is under
// it walks down the set along p, so the cost grows with the path's length, not the set's size
func hasPrefixIn(s *fieldpath.Set, p fieldpath.Path) bool {
	// going down the set along each element of p
	for _, pe := range p {
		// checking if the set holds the path up to this element, if so p is at or under it
		if s.Members.Has(pe) {
			return true
		}
		c, ok := s.Children.Get(pe)
		// checking if the set holds nothing under this element, if so no prefix of p is in it
		if !ok {
			return false
		}
		s = c
	}
	return false
}

// hasPrefix takes two paths and tells if p starts with prefix, so p is prefix itself or something under it
func hasPrefix(p, prefix fieldpath.Path) bool {
	// checking if prefix is longer than p, if so it cant be a prefix
	if len(prefix) > len(p) {
		return false
	}
	// comparing each element of prefix with the same one in p
	for i := range prefix {
		// checking if this element differs, if so prefix isnt a prefix of p
		if !prefix[i].Equals(p[i]) {
			return false
		}
	}
	return true
}

// pruner removes paths from one object
// it marks the list items it removes instead of cutting them out one at a time, and finds items through an index, so removing thousands of items from one list stays fast
// finish rebuilds each list it removed items from once, keeping the order of the items that stay
type pruner struct {
	// lists holds the state of each list an item was looked up in, by the map holding it and its field name
	lists map[listID]*listState
}

// listID names a list by the map holding it and the field it sits in
type listID struct {
	parent uintptr
	field  string
}

// listState is a list being pruned, the items it held at the start and which of them are removed
type listState struct {
	// parent and field are where the list sits, so finish can write the rebuilt list back
	parent map[string]any
	field  string
	// items are the list's items at the start, removed holds true for each one removed since, and live counts the rest
	items   []any
	removed []bool
	live    int
	// index maps a key's field names, or "" for values, to the positions of the items for each key
	// a key whose items cant all be indexed maps to nil, and lookups for it go through the items one by one
	index map[string]map[string][]int
}

// newPruner gives back a pruner with nothing removed yet
func newPruner() *pruner {
	return &pruner{lists: map[listID]*listState{}}
}

// removePath deletes the field or list item p names from obj, and any map or list it leaves empty, and tells if something was removed
func (pr *pruner) removePath(obj map[string]any, p fieldpath.Path) bool {
	// checking if p is empty or doesnt start with a field name, if so it cant name anything in an object
	if len(p) == 0 || p[0].FieldName == nil {
		return false
	}
	// invoking removeIn to walk down and remove it, its defined below
	return pr.removeIn(obj, p)
}

// removeIn removes p from node, which must be a map when p names a field and a list when it names a list item, and tells if something was removed
// it calls itself to walk down the path, dropping the maps it leaves empty on the way back
func (pr *pruner) removeIn(node any, p fieldpath.Path) bool {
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
		// checking if the field is a list, if so the item p names is found through the list's state
		if list, ok := c.([]any); ok {
			// invoking list to get the list's state, its defined below
			l := pr.list(n, *pe.FieldName, list)
			// invoking find to get the item p names, its defined below
			i := l.find(p[1])
			// checking if the item isnt in the list, if so it gives back false
			if i < 0 {
				return false
			}
			// checking if p ends at the item, if so the item is marked removed and finish cuts it out
			if len(p) == 2 {
				l.removed[i] = true
				l.live--
				// checking if the list is left empty, if so the field goes too
				if l.live == 0 {
					delete(n, *pe.FieldName)
				}
				return true
			}
			// invoking removeIn again inside the item, an item left empty stays
			return pr.removeIn(list[i], p[2:])
		}
		// invoking removeIn again one level down, if it removed no field there this level stays as it was
		if !pr.removeIn(c, p[1:]) {
			return false
		}
		// invoking empty to check if the field was left empty, if so it goes too, its defined below
		if empty(n[*pe.FieldName]) {
			delete(n, *pe.FieldName)
		}
		return true
	case []any:
		// a list inside a list, whose items are never removed, so its searched as it is
		// invoking listIndex to find the item p names, its defined below
		i := listIndex(n, pe)
		// checking if the item isnt there, or p ends at it, an entire item inside a nested list isnt removed here
		if i < 0 || len(p) == 1 {
			return false
		}
		// invoking removeIn again inside the item
		return pr.removeIn(n[i], p[1:])
	}
	return false
}

// list takes a map, a field name and the list in it and gives back the list's state, starting one when the list hasnt been seen
func (pr *pruner) list(parent map[string]any, field string, items []any) *listState {
	id := listID{parent: reflect.ValueOf(parent).Pointer(), field: field}
	// checking if the list has a state already, if so its the one
	if l, ok := pr.lists[id]; ok {
		return l
	}
	l := &listState{parent: parent, field: field, items: items, removed: make([]bool, len(items)), live: len(items)}
	pr.lists[id] = l
	return l
}

// finish rebuilds each list items were removed from, keeping the order of the items that stay
func (pr *pruner) finish() {
	// going through each list, rebuilding the ones that lost items but not all of them
	for _, l := range pr.lists {
		// checking if the list lost no items or all of them, if so theres nothing to rebuild, an emptied list's field is gone already
		if l.live == len(l.items) || l.live == 0 {
			continue
		}
		kept := make([]any, 0, l.live)
		// going through the items, keeping the ones not removed
		for i, item := range l.items {
			// checking if the item is removed, if so its left out
			if !l.removed[i] {
				kept = append(kept, item)
			}
		}
		l.parent[l.field] = kept
	}
}

// find takes a path element and gives back the position of the first item it names that isnt removed, by key fields, by value or by index, or -1 when its not there
func (l *listState) find(pe fieldpath.PathElement) int {
	// checking if pe names the item by index, if so its the index among the items not removed
	if pe.Index != nil {
		n := *pe.Index
		// going through the items not removed, counting down to the one at the index
		for i := range l.items {
			// checking if the item is removed, if so it doesnt count
			if l.removed[i] {
				continue
			}
			// checking if this is the item at the index
			if n == 0 {
				return i
			}
			n--
		}
		return -1
	}
	// checking if pe names neither key fields nor a value, if so it names no item
	if pe.Key == nil && pe.Value == nil {
		return -1
	}
	// invoking positions to get the items that might match, its defined below
	candidates, indexed := l.positions(pe)
	// checking if theres no index for pe, if so every item is a candidate
	if !indexed {
		// going through the items for the first one not removed that pe names, itemMatches is defined below
		for i, item := range l.items {
			if !l.removed[i] && itemMatches(item, pe) {
				return i
			}
		}
		return -1
	}
	// going through the candidates in order for the first one not removed that pe names
	for _, i := range candidates {
		if !l.removed[i] && itemMatches(l.items[i], pe) {
			return i
		}
	}
	return -1
}

// positions takes a path element naming items by key fields or by value and gives back the positions of the items that might match, in order, and tells if the index could answer
// items that match always share pe's hash, so the first match among the positions is the first match in the list
func (l *listState) positions(pe fieldpath.PathElement) ([]int, bool) {
	// sig names the key fields pe matches on, or is empty for a value
	sig := ""
	// checking if pe names key fields, if so their names make up sig
	if pe.Key != nil {
		names := make([]string, len(*pe.Key))
		for i, f := range *pe.Key {
			names[i] = f.Name
		}
		sig = "k\x00" + strings.Join(names, "\x00")
	}
	// checking if the list has no indexes yet, if so its map of them starts here
	if l.index == nil {
		l.index = map[string]map[string][]int{}
	}
	idx, ok := l.index[sig]
	// checking if this kind of key has no index yet, if so invoking buildIndex to make one, its defined below
	if !ok {
		idx = l.buildIndex(pe)
		l.index[sig] = idx
	}
	// checking if the items couldnt all be indexed, if so the index cant answer
	if idx == nil {
		return nil, false
	}
	// invoking elementHash to get pe's hash, its defined below
	h, ok := elementHash(pe)
	// checking if pe's own values cant be hashed, if so the index cant answer
	if !ok {
		return nil, false
	}
	return idx[h], true
}

// buildIndex takes a path element and gives back each item's position by its hash for the same key fields, or for its value, or nil when an item cant be hashed
func (l *listState) buildIndex(pe fieldpath.PathElement) map[string][]int {
	idx := map[string][]int{}
	// going through each item to add its position under its hash
	for i, item := range l.items {
		var h string
		// checking if pe names items by key fields, if so the item's values for them make the hash
		if pe.Key != nil {
			m, ok := item.(map[string]any)
			// checking if the item isnt a map, if so it has no key fields and never matches
			if !ok {
				continue
			}
			var b strings.Builder
			missing := false
			// going through each key field, adding the item's value for it to the hash
			for _, f := range *pe.Key {
				v, ok := m[f.Name]
				// checking if the item lacks the key field, if so it never matches
				if !ok {
					missing = true
					break
				}
				// invoking valueHash to hash the value, its defined below
				s, ok := valueHash(value.NewValueInterface(v))
				// checking if the value cant be hashed, if so theres no index for this key
				if !ok {
					return nil
				}
				b.WriteString(s)
				b.WriteByte(0)
			}
			// checking if a key field was missing, if so the item is left out
			if missing {
				continue
			}
			h = b.String()
		} else {
			s, ok := valueHash(value.NewValueInterface(item))
			// checking if the item cant be hashed, if so theres no index for values
			if !ok {
				return nil
			}
			h = s
		}
		idx[h] = append(idx[h], i)
	}
	return idx
}

// elementHash takes a path element naming items by key fields or by value and gives back its hash, matching the one buildIndex gives the items it names
func elementHash(pe fieldpath.PathElement) (string, bool) {
	// checking if pe names a value, if so its hash is the value's
	if pe.Key == nil {
		return valueHash(*pe.Value)
	}
	var b strings.Builder
	// going through each key field, adding its value to the hash
	for _, f := range *pe.Key {
		s, ok := valueHash(f.Value)
		// checking if the value cant be hashed, if so neither can pe
		if !ok {
			return "", false
		}
		b.WriteString(s)
		b.WriteByte(0)
	}
	return b.String(), true
}

// valueHash takes a scalar value and gives back a string that equal values share, or false for a map or a list
// numbers hash as floats, since value.Equals compares an int and a float as floats
func valueHash(v value.Value) (string, bool) {
	// checking which kind of value v is
	switch {
	case v.IsFloat():
		return floatHash(v.AsFloat()), true
	case v.IsInt():
		return floatHash(float64(v.AsInt())), true
	case v.IsString():
		return "s" + v.AsString(), true
	case v.IsBool():
		return "b" + strconv.FormatBool(v.AsBool()), true
	case v.IsNull():
		return "z", true
	}
	return "", false
}

// floatHash takes a number and gives back its hash, the same for 0 and -0 since they're equal
func floatHash(f float64) string {
	// checking if f is zero, if so its written as positive zero
	if f == 0 {
		f = 0
	}
	return "f" + strconv.FormatUint(math.Float64bits(f), 16)
}

// listIndex takes a list and a path element and finds the list item pe names, by key fields, by value or by index, and gives back its index or -1 when its not there
func listIndex(list []any, pe fieldpath.PathElement) int {
	// checking if pe names the item by index
	if pe.Index != nil {
		// checking if the index is inside the list
		if *pe.Index >= 0 && *pe.Index < len(list) {
			return *pe.Index
		}
		return -1
	}
	// checking if pe names neither key fields nor a value, if so it names no item
	if pe.Key == nil && pe.Value == nil {
		return -1
	}
	// going through the items for the first one pe names, itemMatches is defined below
	for i, item := range list {
		if itemMatches(item, pe) {
			return i
		}
	}
	return -1
}

// itemMatches takes a list item and a path element naming items by key fields or by value and tells if pe names the item
func itemMatches(item any, pe fieldpath.PathElement) bool {
	// checking if pe names a value, if so the item must equal it
	if pe.Key == nil {
		return value.Equals(value.NewValueInterface(item), *pe.Value)
	}
	m, ok := item.(map[string]any)
	// checking if the item isnt a map, if so it has no key fields
	if !ok {
		return false
	}
	// comparing each key field with the item's value for it
	for _, f := range *pe.Key {
		v, ok := m[f.Name]
		// checking if the item lacks the key field or has another value, if so its not the one
		if !ok || !value.Equals(value.NewValueInterface(v), f.Value) {
			return false
		}
	}
	return true
}

// empty takes a value and tells if its a map or list with no entries, so removeIn can drop what a removal left empty
func empty(v any) bool {
	// checking if v is a map or a list, anything else doesnt count as empty
	switch n := v.(type) {
	case map[string]any:
		return len(n) == 0
	case []any:
		return len(n) == 0
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
