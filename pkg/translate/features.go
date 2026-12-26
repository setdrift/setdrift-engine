// says what the export's service mesh, monitoring, ingress, load balancing, GitOps, backup, DNS, registry, storage, policy, security and identity features are on the target, from the capability map's feature table

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	clusterprofile "setdrift.io/setdrift-engine/pkg/profile"
)

// features takes the export's objects and the source cluster profile's components, workload identities and component versions, and adds a README note for each mesh, monitoring, ingress, load balancing, DNS or registry feature they show, naming the target's equivalent, or what to run where it has none, and what doesn't carry over
// a feature is shown by its kinds in the export, and one with no kinds of its own, like the AKS Istio add-on, by the profile's component of its name, the profile's workload identity that shows it or, for the add-on, by namespaces labeled with its revision
// the objects themselves are translated as before, a feature only another platform serves gets its decision from object, so this only says what the target has in its place
func (t *translator) features(objs []*unstructured.Unstructured, components, identities []string, versions map[string]string) {
	kinds := map[string]bool{}
	// the export's Gateways by their class, each as namespace/name
	gateways := map[string][]string{}
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		kinds[gvk.Kind+"."+gvk.Group] = true
		// checking if its a Gateway, if so its listed under its class
		if gvk.Kind+"."+gvk.Group == capability.GatewayKind {
			cls, _, _ := unstructured.NestedString(o.Object, "spec", "gatewayClassName")
			gateways[cls] = append(gateways[cls], qualified(o))
		}
	}
	// invoking shownByName for the features without kinds the export shows and what shows each, its defined below
	byName := shownByName(objs, components)
	// going through the profile's workload identities, each shows its row when the row's component doesnt already, invoking IdentityFeature, its defined in pkg/capability/features.go
	for _, w := range identities {
		if f := t.m.IdentityFeature(w); f != nil && byName[f.Name] == "" {
			byName[f.Name] = "the source cluster's profile lists workload identity " + w
		}
	}
	for i := range t.m.Features {
		f := &t.m.Features[i]
		// the feature's kinds the export has, by kind, in the table's order
		var present []string
		for _, k := range f.Kinds {
			if kind, _, _ := strings.Cut(k, "."); kinds[k] && !slices.Contains(present, kind) {
				present = append(present, kind)
			}
		}
		// invoking gatewaysOf for the export's Gateways of the feature's classes, its defined below
		gws := gatewaysOf(f, gateways)
		shown := strings.Join(append(slices.Clone(present), gws...), ", ")
		// checking if its a feature with no kinds, if so what shows it is its name
		if len(f.Kinds) == 0 {
			shown = byName[f.Name]
		}
		// checking if the export shows the feature, and the table speaks for the target, if not its the feature's own platform, or one the table doesnt cover
		e := f.For(t.to)
		if shown == "" || e == nil {
			continue
		}
		t.r.Notes = append(t.r.Notes, featureNote(f, e, shown, t.tgt.Name, featureKinds(f, kinds, len(gws) > 0), len(present) > 0 || len(gws) == 0, versions[f.Name]))
	}
}

// gatewaysOf takes a feature and the export's Gateways by class, and gives back those of the feature's classes, each as "Gateway namespace/name of class c", sorted
func gatewaysOf(f *capability.Feature, gateways map[string][]string) []string {
	var out []string
	for _, cls := range f.GatewayClasses {
		refs := slices.Sorted(slices.Values(gateways[cls]))
		// checking if the export has any, if so theyre named together with their class
		if len(refs) == 1 {
			out = append(out, fmt.Sprintf("Gateway %s of class %s", refs[0], cls))
		} else if len(refs) > 1 {
			out = append(out, fmt.Sprintf("Gateways %s of class %s", someOf(refs), cls))
		}
	}
	return out
}

// featureKinds takes a feature, the export's kinds and whether it has the feature's Gateways, and gives back the kinds its gaps are said for
// for a feature with gateway classes, a Gateway of another class isnt the feature's, so the Gateway kind counts only for the feature's Gateways
func featureKinds(f *capability.Feature, kinds map[string]bool, gws bool) map[string]bool {
	if len(f.GatewayClasses) == 0 {
		return kinds
	}
	out := maps.Clone(kinds)
	delete(out, capability.GatewayKind)
	if gws {
		out[capability.GatewayKind] = true
	}
	return out
}

// featureNote takes a feature, what it is on the target, what in the export shows it, the target's name, the export's kinds, whether its more than the feature's Gateways that show it and the source's version of it, and gives back the README note
// a feature shown only by its Gateways gets the target's equivalent for them, one shown by its own kinds too gets both
func featureNote(f *capability.Feature, e *capability.Equivalent, shown, target string, kinds map[string]bool, own bool, version string) string {
	parts := []string{fmt.Sprintf("The export uses %s (%s)", f.Title, shown)}
	// checking if the feature is retired, if so thats said first
	if f.Retired != "" {
		parts = append(parts, f.Retired)
	}
	// checking if the export shows the feature by more than its Gateways, if so its equivalent is said
	if own {
		// checking if the target has an equivalent, if not what to run instead is said
		if e.Equivalent != "" {
			parts = append(parts, fmt.Sprintf("On %s the equivalent is %s", target, e.Equivalent))
		} else {
			parts = append(parts, e.Instead)
		}
		if e.Also != "" {
			parts = append(parts, e.Also)
		}
	}
	// checking if the export has the feature's Gateways, if so the target's equivalent for them is said
	if len(f.GatewayClasses) > 0 && kinds[capability.GatewayKind] {
		parts = append(parts, fmt.Sprintf("For its Gateways, on %s the equivalent is %s", target, e.Gateways))
	}
	// invoking GapsFor for what doesnt carry over, the gaps about kinds the export doesnt have or versions the source doesnt run are left out, its defined in pkg/capability/features.go
	parts = append(parts, e.GapsFor(kinds, version)...)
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
