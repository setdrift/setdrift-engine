// says what the export's service mesh, monitoring, ingress and load balancing features are on the target, from the capability map's feature table

package translate

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	clusterprofile "setdrift.io/setdrift-engine/pkg/profile"
)

// features takes the export's objects and the source cluster profile's components, and adds a README note for each mesh, monitoring, ingress or load balancing feature they show, naming the target's equivalent, or what to run where it has none, and what doesn't carry over
// a feature is shown by its kinds in the export, and one with no kinds of its own, like the AKS Istio add-on, by the profile's component of its name or, for the add-on, by namespaces labeled with its revision
// the objects themselves are translated as before, a feature only another platform serves gets its decision from object, so this only says what the target has in its place
func (t *translator) features(objs []*unstructured.Unstructured, components []string) {
	kinds := map[string]bool{}
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		kinds[gvk.Kind+"."+gvk.Group] = true
	}
	// invoking shownByName for the features without kinds the export shows and what shows each, its defined below
	byName := shownByName(objs, components)
	for i := range t.m.Features {
		f := &t.m.Features[i]
		// the feature's kinds the export has, by kind, in the table's order
		var present []string
		for _, k := range f.Kinds {
			if kind, _, _ := strings.Cut(k, "."); kinds[k] && !slices.Contains(present, kind) {
				present = append(present, kind)
			}
		}
		shown := strings.Join(present, ", ")
		// checking if its a feature with no kinds, if so what shows it is its name
		if len(f.Kinds) == 0 {
			shown = byName[f.Name]
		}
		// checking if the export shows the feature, and the table speaks for the target, if not its the feature's own platform, or one the table doesnt cover
		e := f.For(t.to)
		if shown == "" || e == nil {
			continue
		}
		t.r.Notes = append(t.r.Notes, featureNote(f, e, shown, t.tgt.Name, kinds))
	}
}

// featureNote takes a feature, what it is on the target, what in the export shows it, the target's name and the export's kinds, and gives back the README note
func featureNote(f *capability.Feature, e *capability.Equivalent, shown, target string, kinds map[string]bool) string {
	parts := []string{fmt.Sprintf("The export uses %s (%s)", f.Title, shown)}
	// checking if the feature is retired, if so thats said first
	if f.Retired != "" {
		parts = append(parts, f.Retired)
	}
	// checking if the target has an equivalent, if not what to run instead is said
	if e.Equivalent != "" {
		parts = append(parts, fmt.Sprintf("On %s the equivalent is %s", target, e.Equivalent))
	} else {
		parts = append(parts, e.Instead)
	}
	if e.Also != "" {
		parts = append(parts, e.Also)
	}
	// invoking GapsFor for what doesnt carry over, the gaps about kinds the export doesnt have are left out, its defined in pkg/capability/features.go
	parts = append(parts, e.GapsFor(kinds)...)
	return strings.Join(parts, ". ") + "."
}

// shownByName takes the export's objects and the source cluster profile's components, and gives back what shows each feature known by name, by the feature's name
// the AKS Istio add-on shows in the namespaces labeled with its revisions, read from the export itself so an export without its snapshot still shows it, and otherwise in the profile
// a profile that doesnt list the add-on has the last word, it read the whole cluster, and a label left from an add-on turned off for the application routing add-on's Gateway API isnt a mesh
// a namespace labeled with a revision tag shows the add-on through the profile, which reads the tag's webhook
func shownByName(objs []*unstructured.Unstructured, components []string) map[string]string {
	out := map[string]string{}
	var labeled []string
	for _, o := range objs {
		// checking if its a namespace labeled with an AKS Istio add-on revision, invoking AKSIstioRevisionOf, its defined in pkg/profile/components.go
		if gvk := o.GroupVersionKind(); gvk.Group == "" && gvk.Kind == "Namespace" {
			if rev := clusterprofile.AKSIstioRevisionOf(o.GetLabels()); rev != "" {
				labeled = append(labeled, o.GetName()+" with istio.io/rev="+rev)
			}
		}
	}
	for _, c := range components {
		out[c] = "the source cluster's profile lists " + c
	}
	// checking if any namespace is labeled with the add-on's revision and the profile, when theres one, lists the add-on too, if so those namespaces are what shows it
	if len(labeled) > 0 && (len(components) == 0 || slices.Contains(components, "aks-istio-addon")) {
		slices.Sort(labeled)
		out["aks-istio-addon"] = "namespaces " + strings.Join(labeled, ", ")
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
