// measures pruneControllerFields on typical objects and on very large custom resources

package normalize

import (
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// benchShape is the size of a generated object, items in its spec list and fields in each item, split between managers
type benchShape struct {
	// userItems and controllerItems are how many spec.items a user and a controller own
	userItems, controllerItems int
	// fields is how many fields each item holds
	fields int
	// userManagers and controllerManagers are how many managedFields entries split each side's fields
	userManagers, controllerManagers int
}

// benchObject takes a shape and gives back an object whose managedFields match its fields
// a user owns spec.items u-0 and on, a controller owns spec.items c-0 and on, and status
func benchObject(tb testing.TB, s benchShape) *unstructured.Unstructured {
	tb.Helper()
	var items, status []any
	user := make([]*fieldpath.Set, s.userManagers)
	ctrl := make([]*fieldpath.Set, s.controllerManagers)
	for i := range user {
		user[i] = fieldpath.NewSet(fieldpath.MakePathOrDie("metadata", "labels", "app"))
	}
	for i := range ctrl {
		ctrl[i] = fieldpath.NewSet()
	}
	// add takes an item name and the sets to spread its fields across, and adds the item to the object and its fields to the sets
	add := func(name string, sets []*fieldpath.Set, n int) {
		item := map[string]any{"name": name}
		key := fieldpath.KeyByFields("name", name)
		sets[n%len(sets)].Insert(fieldpath.MakePathOrDie("spec", "items", key))
		sets[n%len(sets)].Insert(fieldpath.MakePathOrDie("spec", "items", key, "name"))
		for f := range s.fields {
			field := fmt.Sprintf("field%d", f)
			item[field] = fmt.Sprintf("v%d", f)
			sets[(n+f)%len(sets)].Insert(fieldpath.MakePathOrDie("spec", "items", key, field))
		}
		items = append(items, item)
	}
	for i := range s.userItems {
		add(fmt.Sprintf("u-%d", i), user, i)
	}
	for i := range s.controllerItems {
		add(fmt.Sprintf("c-%d", i), ctrl, i)
		// a status entry per controller item too, like an operator's per-resource health
		name := fmt.Sprintf("c-%d", i)
		status = append(status, map[string]any{"name": name, "health": "Healthy"})
		ctrl[i%len(ctrl)].Insert(fieldpath.MakePathOrDie("status", "resources", fieldpath.KeyByFields("name", name), "health"))
	}
	var entries []metav1.ManagedFieldsEntry
	// entry takes a manager and its set and gives back the managedFields entry for them
	entry := func(manager string, set *fieldpath.Set) metav1.ManagedFieldsEntry {
		b, err := set.ToJSON()
		if err != nil {
			tb.Fatal(err)
		}
		return metav1.ManagedFieldsEntry{Manager: manager, Operation: metav1.ManagedFieldsOperationUpdate, FieldsType: "FieldsV1", FieldsV1: metav1.NewFieldsV1(string(b))}
	}
	for i, set := range user {
		entries = append(entries, entry(fmt.Sprintf("helm-%d", i), set))
	}
	controllers := []string{"kube-controller-manager", "kubelet", "kube-scheduler", "cloud-controller-manager", "kube-apiserver"}
	for i, set := range ctrl {
		entries = append(entries, entry(controllers[i%len(controllers)], set))
	}
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Big",
		"metadata": map[string]any{"name": "shop", "namespace": "acme", "labels": map[string]any{"app": "shop"}},
		"spec":     map[string]any{"items": items},
	}}
	if len(status) > 0 {
		u.Object["status"] = map[string]any{"resources": status}
	}
	u.SetManagedFields(entries)
	// a round trip through json keeps the values the types a decoded object has
	b, err := u.MarshalJSON()
	if err != nil {
		tb.Fatal(err)
	}
	out := &unstructured.Unstructured{}
	if err := out.UnmarshalJSON(b); err != nil {
		tb.Fatal(err)
	}
	return out
}

// benchShapes are the sizes measured, a typical object and custom resources up to tens of thousands of fields
var benchShapes = map[string]benchShape{
	"typical":          {userItems: 3, controllerItems: 2, fields: 8, userManagers: 2, controllerManagers: 1},
	"large-user-only":  {userItems: 1000, controllerItems: 0, fields: 10, userManagers: 4, controllerManagers: 1},
	"large-split":      {userItems: 500, controllerItems: 500, fields: 10, userManagers: 4, controllerManagers: 4},
	"very-large-split": {userItems: 2000, controllerItems: 2000, fields: 10, userManagers: 8, controllerManagers: 8},
	// thousands of items leave one list, like an operator's per-resource entries
	"large-controller-list": {userItems: 100, controllerItems: 5000, fields: 4, userManagers: 2, controllerManagers: 2},
}

// BenchmarkPruneControllerFields measures one pruning pass per object shape, the object copy is left out of the timing
func BenchmarkPruneControllerFields(b *testing.B) {
	for _, name := range []string{"typical", "large-user-only", "large-split", "very-large-split", "large-controller-list"} {
		b.Run(name, func(b *testing.B) {
			src := benchObject(b, benchShapes[name])
			b.ReportAllocs()
			for b.Loop() {
				b.StopTimer()
				o := resource.New(src.DeepCopy())
				b.StartTimer()
				pruneControllerFields(o, defaultControllerManagers)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
