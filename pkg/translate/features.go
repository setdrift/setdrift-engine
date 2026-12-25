// says what the export's service mesh, monitoring, ingress and load balancing features are on the target, from the capability map's feature table

package translate

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// features takes the export's objects and adds a README note for each mesh, monitoring, ingress or load balancing feature their kinds show, naming the target's equivalent, or what to run where it has none, and what doesn't carry over
// the objects themselves are translated as before, a feature only another platform serves gets its decision from object, so this only says what the target has in its place
func (t *translator) features(objs []*unstructured.Unstructured) {
	kinds := map[string]bool{}
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		kinds[gvk.Kind+"."+gvk.Group] = true
	}
	// invoking FeaturesOf for the features the kinds show, its defined in pkg/capability/features.go
	for _, f := range t.m.FeaturesOf(kinds) {
		e := f.For(t.to)
		// checking if the table speaks for the target, if not its the feature's own platform, or one the table doesnt cover
		if e == nil {
			continue
		}
		// the feature's kinds the export has, by kind, in the table's order
		var present []string
		for _, k := range f.Kinds {
			if kind, _, _ := strings.Cut(k, "."); kinds[k] && !slices.Contains(present, kind) {
				present = append(present, kind)
			}
		}
		parts := []string{fmt.Sprintf("The export uses %s (%s)", f.Title, strings.Join(present, ", "))}
		// checking if the feature is retired, if so thats said first
		if f.Retired != "" {
			parts = append(parts, f.Retired)
		}
		// checking if the target has an equivalent, if not what to run instead is said
		if e.Equivalent != "" {
			parts = append(parts, fmt.Sprintf("On %s the equivalent is %s", t.tgt.Name, e.Equivalent))
		} else {
			parts = append(parts, e.Instead)
		}
		if e.Also != "" {
			parts = append(parts, e.Also)
		}
		// invoking GapsFor for what doesnt carry over, the gaps about kinds the export doesnt have are left out, its defined in pkg/capability/features.go
		parts = append(parts, e.GapsFor(kinds)...)
		t.r.Notes = append(t.r.Notes, strings.Join(parts, ". ")+".")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
