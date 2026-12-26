// removes the defaults the API server fills into custom resources from their CustomResourceDefinition's schema, when no field manager sent them
// the API server writes a schema default on every read and write, so a resource applied from Git without it shows it as a difference, and its value can change between operator versions
// it needs the object's managedFields as proof, from files without them the object stays as it is, and it needs the CustomResourceDefinition in the same capture
// after a client-side apply the last-applied annotation is the proof, kubectl create without --save-config and Helm 3 leave none, so their defaults stay
// the annotation is the proof only while the client-side applier is the newest writer of the spec, Helm adopting a client-side applied object leaves it stale

package normalize

import (
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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
// a client-side apply, by kubectl or Argo CD, owns the defaults the API server filled in, so for it the last-applied annotation is the proof, see sentProof below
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
	// others is what managers other than the client-side applier own, the applier is the one that wrote the last-applied annotation
	others := fieldpath.NewSet()
	applier := false
	// appliedAt is when the client-side applier last wrote, newer tells if another manager wrote the spec at or after it, or at an unknown time
	var appliedAt *metav1.Time
	newer := false
	var writers []metav1.ManagedFieldsEntry
	// going through each managedFields entry to add its fields to what managers own
	for _, e := range entries {
		// invoking kube.FieldSet to read the entry's fields, its defined in internal/kube/kube.go
		s, err := kube.FieldSet(e)
		// checking if the entry couldnt be read, if so the object stays, an unreadable entry might own any field
		if err != nil {
			return
		}
		// checking if the entry has no fields, if so it owns nothing
		if s == nil {
			continue
		}
		owned = owned.Union(s)
		// checking if its an update that wrote the last-applied annotation, a client-side apply, if so its fields arent counted in others
		if e.Operation == metav1.ManagedFieldsOperationUpdate && s.Has(lastAppliedPath) {
			applier = true
			appliedAt = e.Time
			continue
		}
		others = others.Union(s)
		// invoking writesSpec to check if the entry owns anything outside metadata and status, its defined below
		if writesSpec(s) {
			writers = append(writers, e)
		}
	}
	// going through the other spec writers, checking if one wrote at or after the client-side apply, a missing time counts as newer
	for _, e := range writers {
		if appliedAt == nil || e.Time == nil || !e.Time.Before(appliedAt) {
			newer = true
		}
	}
	// invoking sentProof to read what the client-side apply sent, its defined below
	sent := sentProof(o)
	// checking if theres no applier, no readable annotation, or a newer spec writer, if so only managedFields are the proof, as all owned by others
	// a newer writer, like Helm adopting the object, can send a field equal to what the API server filled in, and an update that changes no value takes no ownership
	if !applier || !sent.known || newer {
		others, sent = allOwned, proof{}
	}
	// invoking dropDefaults on the object's top-level fields, its defined below
	dropDefaults(o.Object, root, owned, others, sent, rootFields)
}

// writesSpec takes the fields a managedFields entry owns and tells if any is outside metadata and status, the top-level fields the walk skips
func writesSpec(s *fieldpath.Set) bool {
	found := false
	// check looks at one top-level element and notes if its a field the walk goes into
	check := func(pe fieldpath.PathElement) {
		if pe.FieldName != nil && !rootFields[*pe.FieldName] {
			found = true
		}
	}
	s.Members.Iterate(check)
	s.Children.Iterate(check)
	return found
}

// lastAppliedKey is the annotation a client-side apply leaves, holding the object as it was sent
const lastAppliedKey = "kubectl.kubernetes.io/last-applied-configuration"

// lastAppliedPath is the annotation's path in managedFields, the manager that owns it is the client-side applier
var lastAppliedPath = fieldpath.MakePathOrDie("metadata", "annotations", lastAppliedKey)

// allOwned stands for a value a manager owns in full, ownership and itemOwnership give back that all of it is owned
var allOwned = fieldpath.NewSet()

// proof is what the last-applied annotation tells at one place in the object, known is false where it tells nothing
// present tells if the field was sent, shape is its shape from resource.Shape when it was
type proof struct {
	known, present bool
	shape          any
}

// sentProof takes a custom resource and gives back the proof at its top, from the shape the redactor kept or else the annotation itself
func sentProof(o *resource.Object) proof {
	shape := o.AppliedShape
	// checking if the redactor kept no shape, as when the normalizer runs alone, if so the annotation is read
	if shape == nil {
		var m map[string]any
		// checking if the annotation is there and parses as JSON
		if last, ok := o.GetAnnotations()[lastAppliedKey]; ok && json.Unmarshal([]byte(last), &m) == nil && m != nil {
			// invoking resource.Shape to keep only the fields, its defined in pkg/resource/resource.go
			shape, _ = resource.Shape(m).(map[string]any)
		}
	}
	// checking if theres still no shape, if so the annotation tells nothing
	if shape == nil {
		return proof{}
	}
	return proof{known: true, present: true, shape: shape}
}

// field takes the proof at an object and gives back the proof at one of its fields
func (p proof) field(name string) proof {
	// checking if this place wasnt sent, if so nothing under it was
	if p.known && !p.present {
		return p
	}
	m, ok := p.shape.(map[string]any)
	// checking if theres no proof here, or what was sent isnt an object, if so nothing is known of the field
	if !p.known || !ok {
		return proof{}
	}
	c, sent := m[name]
	return proof{known: true, present: sent, shape: c}
}

// item takes the proof at a list and gives back the proof at its item i of n
// a client-side apply replaces a custom resource's lists in full, so an item sent is at the same place when the list has the same length
func (p proof) item(i, n int) proof {
	// checking if the list wasnt sent, if so none of its items were
	if p.known && !p.present {
		return p
	}
	l, ok := p.shape.([]any)
	// checking if theres no proof here, or the list sent has another length, if so nothing is known of the item
	if !p.known || !ok || len(l) != n {
		return proof{}
	}
	return proof{known: true, present: true, shape: l[i]}
}

// dropDefaults takes an object, its schema, what managers own under it and what others than the client-side applier own, nil for nothing, and the last-applied proof
// it removes each field that holds its default when no manager owns it, or when the client-side apply didnt send it and no other manager owns it
// a field the last-applied annotation holds always stays, it goes into the fields that stay so the defaults nested inside them go too, skip names fields to leave alone
func dropDefaults(obj map[string]any, sch map[string]any, owned, others *fieldpath.Set, sent proof, skip map[string]bool) {
	props, _ := sch["properties"].(map[string]any)
	// going through each field of the object
	for name, v := range obj {
		// checking if the field is one to leave alone
		if skip[name] {
			continue
		}
		pe := fieldpath.PathElement{FieldName: &name}
		// invoking ownership to read what managers and the others own of the field, its defined below
		full, child := ownership(owned, pe)
		otherFull, otherChild := ownership(others, pe)
		fieldSent := sent.field(name)
		ps, known := props[name].(map[string]any)
		// checking if the schema doesnt name the field, if so its values follow additionalProperties, which a map key never defaults
		if !known {
			// checking if the schema has a schema for the values and some proof leaves part of it unowned, if so the walk goes into this one
			if ap, ok := sch["additionalProperties"].(map[string]any); ok && (!full || !otherFull) {
				// invoking dropIn to go into the value, its defined below
				dropIn(v, ap, child, otherChild, fieldSent, full, otherFull)
			}
			continue
		}
		// checking if a manager set the value in full and the annotation cant prove otherwise, if so all of it stays
		if full && otherFull {
			continue
		}
		// unowned is true when no manager owns the field or anything under it, unsent when the client-side apply didnt send it and no other manager owns any of it
		unowned := !full && child == nil
		unsent := fieldSent.known && !fieldSent.present && !otherFull && otherChild == nil
		// checking if the field has a default, one of the proofs holds, and it holds the default as the API server fills it in
		if def, ok := ps["default"]; ok && (unowned || unsent) && !(fieldSent.known && fieldSent.present) {
			// invoking filled to apply the defaults nested in the default, the way the API server does, its defined below
			if value.Equals(value.NewValueInterface(v), value.NewValueInterface(filled(def, ps))) {
				delete(obj, name)
				continue
			}
		}
		// invoking dropIn to go into the value, its defined below
		dropIn(v, ps, child, otherChild, fieldSent, full, otherFull)
	}
}

// dropIn takes a value, its schema, what managers and the others own under it, the last-applied proof, and if each owns the value in full, and removes the defaults inside it
func dropIn(v any, sch map[string]any, owned, others *fieldpath.Set, sent proof, full, otherFull bool) {
	// checking if managers own the value in full, if so allOwned stands for it below
	if full {
		owned = allOwned
	}
	// checking if the others own the value in full, if so allOwned stands for it below
	if otherFull {
		others = allOwned
	}
	switch n := v.(type) {
	case map[string]any:
		// invoking dropDefaults to go through the object's fields, its defined above
		dropDefaults(n, sch, owned, others, sent, nil)
	case []any:
		itemSchema, _ := sch["items"].(map[string]any)
		// checking if the list has no schema for its items, if so theres no default in them
		if itemSchema == nil {
			return
		}
		// going through each item
		for i, item := range n {
			// invoking itemOwnership to find what managers and the others own of this item, its defined below
			itemFull, child := itemOwnership(owned, item)
			itemOtherFull, otherChild := itemOwnership(others, item)
			// checking if a manager set the item in full and the annotation cant prove otherwise, if so it stays as it is
			if itemFull && itemOtherFull {
				continue
			}
			// invoking dropIn to go into the item, its defined above
			dropIn(item, itemSchema, child, otherChild, sent.item(i, len(n)), itemFull, itemOtherFull)
		}
	}
}

// ownership takes what managers own at a level and one of its elements and tells if a manager set the element's value in full, and gives back what they own under it, nil for nothing
// a member with nothing under it is a leaf, owned in full, a member with fields under it only says the manager owns the field exists, like the "." entry of an update
func ownership(owned *fieldpath.Set, pe fieldpath.PathElement) (bool, *fieldpath.Set) {
	// checking if the level is owned in full, if so so is the element
	if owned == allOwned {
		return true, nil
	}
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
	// checking if the list is owned in full, if so so is the item
	if owned == allOwned {
		return true, nil
	}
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
