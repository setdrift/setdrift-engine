// removes the defaults the API server fills into custom resources from their CustomResourceDefinition's schema, when no field manager sent them
// the API server writes a schema default on every read and write, so a resource applied from Git without it shows it as a difference, and its value can change between operator versions
// it needs the object's managedFields as proof, from files without them the object stays as it is, and it needs the CustomResourceDefinition in the same capture

package normalize

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v7/value"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// crdSchemas holds the openAPIV3Schema of each served version of each custom kind in the capture, by GroupKind then version
type crdSchemas map[schema.GroupKind]map[string]map[string]any

// rootFields are the top-level fields the walk skips, the API server sets metadata itself and status is removed anyway
var rootFields = map[string]bool{"apiVersion": true, "kind": true, "metadata": true, "status": true}

// customSchemas takes the captured objects and gives back the schemas of the CustomResourceDefinitions among them, only for the kinds some object has
// the schemas are copied, so later rules on the CustomResourceDefinitions themselves cant change what the custom resources are compared with
func customSchemas(objs []*resource.Object) crdSchemas {
	kinds := map[schema.GroupKind]bool{}
	// going through the objects to find the kinds that are there
	for _, o := range objs {
		kinds[o.GroupVersionKind().GroupKind()] = true
	}
	out := crdSchemas{}
	// going through the objects, looking for CustomResourceDefinitions of those kinds
	for _, o := range objs {
		// checking if its a CustomResourceDefinition, if not its skipped
		if o.GroupVersionKind().GroupKind() != crdGK {
			continue
		}
		group, _, _ := unstructured.NestedString(o.Object, "spec", "group")
		kind, _, _ := unstructured.NestedString(o.Object, "spec", "names", "kind")
		gk := schema.GroupKind{Group: group, Kind: kind}
		// checking if no object of this kind was captured, if so its schema isnt needed
		if !kinds[gk] {
			continue
		}
		// going through the definition's versions to keep each served one's schema
		for _, v := range items(o.Object, "spec", "versions") {
			name, _ := v["name"].(string)
			served, _ := v["served"].(bool)
			sch, _ := v["schema"].(map[string]any)
			root, _ := sch["openAPIV3Schema"].(map[string]any)
			// checking if the version isnt served or has no schema, if so theres nothing to read
			if !served || root == nil || name == "" {
				continue
			}
			// checking if this is the kind's first version, if so its map is made
			if out[gk] == nil {
				out[gk] = map[string]map[string]any{}
			}
			// invoking runtime.DeepCopyJSONValue to keep a copy of the schema, its defined in k8s.io/apimachinery
			out[gk][name] = runtime.DeepCopyJSONValue(root).(map[string]any)
		}
	}
	return out
}

// crdDefaults takes a custom resource and the captured schemas and removes each field whose value is its schema default and that no field manager owns
// a defaulted object no one owns anything in goes in full, one a manager owns part of keeps that part and only its defaulted leaves go
// a value a manager owns in full, like an atomic list, stays with everything in it, the API server records no finer ownership there
func crdDefaults(o *resource.Object, schemas crdSchemas) {
	gvk := o.GroupVersionKind()
	root := schemas[gvk.GroupKind()][gvk.Version]
	// checking if the capture has no schema for the object's version, if so theres no default to compare with
	if root == nil {
		return
	}
	entries := o.GetManagedFields()
	// checking if the object has no managedFields, like one read from files, if so theres no proof of who sent what and it stays
	if len(entries) == 0 {
		return
	}
	owned := fieldpath.NewSet()
	// going through each managedFields entry to add its fields to what managers own
	for _, e := range entries {
		// invoking kube.FieldSet to read the entry's fields, its defined in internal/kube/kube.go
		s, err := kube.FieldSet(e)
		// checking if the entry couldnt be read, if so the object stays, an unreadable entry might own any field
		if err != nil {
			return
		}
		// checking if the entry has fields, if so they are added
		if s != nil {
			owned = owned.Union(s)
		}
	}
	// invoking dropDefaults on the object's top-level fields, its defined below
	dropDefaults(o.Object, root, owned, rootFields)
}

// dropDefaults takes an object, its schema and what managers own under it, nil for nothing, and removes its unowned fields that hold their default
// it goes into the fields that stay, so the defaults nested inside them go too, skip names fields to leave alone
func dropDefaults(obj map[string]any, sch map[string]any, owned *fieldpath.Set, skip map[string]bool) {
	props, _ := sch["properties"].(map[string]any)
	// going through each field of the object
	for name, v := range obj {
		// checking if the field is one to leave alone
		if skip[name] {
			continue
		}
		ps, known := props[name].(map[string]any)
		// checking if the schema doesnt name the field, if so its values follow additionalProperties, which a map key never defaults
		if !known {
			// checking if the schema has a schema for the values, if so the walk goes into this one
			if ap, ok := sch["additionalProperties"].(map[string]any); ok {
				// invoking ownership to read what managers own of the field, its defined below
				if full, child := ownership(owned, fieldpath.PathElement{FieldName: &name}); !full {
					// invoking dropIn to go into the value, its defined below
					dropIn(v, ap, child)
				}
			}
			continue
		}
		// invoking ownership to read what managers own of the field, its defined below
		full, child := ownership(owned, fieldpath.PathElement{FieldName: &name})
		// checking if a manager set the value in full, if so all of it stays
		if full {
			continue
		}
		// checking if the field has a default, no manager owns it or anything under it, and it holds the default as the API server fills it in
		if def, ok := ps["default"]; ok && child == nil {
			// invoking filled to apply the defaults nested in the default, the way the API server does, its defined below
			if value.Equals(value.NewValueInterface(v), value.NewValueInterface(filled(def, ps))) {
				delete(obj, name)
				continue
			}
		}
		// invoking dropIn to go into the value, its defined below
		dropIn(v, ps, child)
	}
}

// dropIn takes a value, its schema and what managers own under it, nil for nothing, and removes the unowned defaults inside it
func dropIn(v any, sch map[string]any, owned *fieldpath.Set) {
	switch n := v.(type) {
	case map[string]any:
		// invoking dropDefaults to go through the object's fields, its defined above
		dropDefaults(n, sch, owned, nil)
	case []any:
		itemSchema, _ := sch["items"].(map[string]any)
		// checking if the list has no schema for its items, if so theres no default in them
		if itemSchema == nil {
			return
		}
		// going through each item
		for _, item := range n {
			// invoking itemOwnership to find what managers own of this item, its defined below
			full, child := itemOwnership(owned, item)
			// checking if a manager set the item in full, if so it stays as it is
			if full {
				continue
			}
			// invoking dropIn to go into the item, its defined above
			dropIn(item, itemSchema, child)
		}
	}
}

// ownership takes what managers own at a level and one of its elements and tells if a manager set the element's value in full, and gives back what they own under it, nil for nothing
// a member with nothing under it is a leaf, owned in full, a member with fields under it only says the manager owns the field exists, like the "." entry of an update
func ownership(owned *fieldpath.Set, pe fieldpath.PathElement) (bool, *fieldpath.Set) {
	// checking if nothing is owned at this level
	if owned == nil {
		return false, nil
	}
	child, ok := owned.Children.Get(pe)
	// checking if nothing is owned under the element, if so its owned in full when its a member
	if !ok || child.Empty() {
		return owned.Members.Has(pe), nil
	}
	return false, child
}

// itemOwnership takes what managers own of a list and one of its items and gives back what they own of the item, the way ownership does
// managers own items of a granular list by their key fields or their value, the item a path element names is found by itemMatches in managedfields.go
func itemOwnership(owned *fieldpath.Set, item any) (bool, *fieldpath.Set) {
	// checking if nothing is owned in the list
	if owned == nil {
		return false, nil
	}
	var found *fieldpath.PathElement
	// going through the elements managers own items by, looking for the one naming this item
	find := func(pe fieldpath.PathElement) {
		// checking if one was found already, or this one names items by index, which a schema list never does
		if found != nil || (pe.Key == nil && pe.Value == nil) {
			return
		}
		// invoking itemMatches to check if pe names this item, its defined in managedfields.go
		if itemMatches(item, pe) {
			found = &pe
		}
	}
	owned.Members.Iterate(find)
	owned.Children.Iterate(find)
	// checking if no manager owns this item, if so nothing in it is owned
	if found == nil {
		return false, nil
	}
	// invoking ownership for the item's element, its defined above
	return ownership(owned, *found)
}

// filled takes a schema default and its field's schema and gives back a copy of the default with the defaults nested inside it applied
// the API server fills a default in, then applies the defaults of the fields inside it, so a defaulted object holds them all
func filled(def any, sch map[string]any) any {
	// invoking runtime.DeepCopyJSONValue to copy the default, so the schema's own value never changes, its defined in k8s.io/apimachinery
	v := runtime.DeepCopyJSONValue(def)
	// invoking applyDefaults on the copy, its defined below
	applyDefaults(v, sch)
	return v
}

// applyDefaults takes a value and its schema and fills in each missing field that has a default, going into each field, map value and list item
func applyDefaults(v any, sch map[string]any) {
	switch n := v.(type) {
	case map[string]any:
		props, _ := sch["properties"].(map[string]any)
		// going through each field the schema names, to fill in its default and go into it
		for name, p := range props {
			ps, _ := p.(map[string]any)
			// checking if the field is missing and has a default, if so the default is filled in
			if _, ok := n[name]; !ok {
				if def, has := ps["default"]; has {
					n[name] = runtime.DeepCopyJSONValue(def)
				}
			}
			// checking if the field is there, if so its defaults are applied in turn
			if c, ok := n[name]; ok {
				applyDefaults(c, ps)
			}
		}
		// checking if the schema has a schema for other keys, if so each of their values is gone into
		if ap, ok := sch["additionalProperties"].(map[string]any); ok {
			for k, c := range n {
				// checking if the key is a named field, those were gone into above
				if _, named := props[k]; !named {
					applyDefaults(c, ap)
				}
			}
		}
	case []any:
		itemSchema, _ := sch["items"].(map[string]any)
		// going through each item to apply its defaults
		for _, item := range n {
			applyDefaults(item, itemSchema)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
