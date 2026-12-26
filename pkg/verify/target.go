// tells, on a cluster other than the export's, which CRDs it serves at other versions than the export's, and which namespaces it holds that the export doesnt have
// both only read, the first from the objects verify already read, the second from one list of the cluster's namespaces

package verify

import (
	"context"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// CRDVersions is a CustomResourceDefinition a cluster already has that serves other versions than the export's
// RESTORE.md creates a CRD only when the cluster doesnt have it, so the cluster's stays and the export's resources of the versions it lacks are refused
type CRDVersions struct {
	// Name is the CRD's name, like widgets.acme.io
	Name string `json:"name"`
	// Cluster are the versions the cluster's CRD serves, sorted
	Cluster []string `json:"cluster"`
	// Export are the versions the export's CRD serves, sorted
	Export []string `json:"export"`
}

// servedVersions takes a CRD and gives back the names of the versions it serves, sorted
func servedVersions(o *unstructured.Unstructured) []string {
	versions, _, _ := unstructured.NestedSlice(o.Object, "spec", "versions")
	var out []string
	// going through each version, keeping the ones served
	for _, v := range versions {
		m, ok := v.(map[string]any)
		// checking if its a version with a name that is served
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		served, _ := m["served"].(bool)
		if name != "" && served {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// crdVersions takes the export's objects and the live ones, and gives back each CRD the cluster has whose served versions differ from the export's, sorted by name
func crdVersions(objs, live []*unstructured.Unstructured) []CRDVersions {
	var out []CRDVersions
	// going through each CRD the cluster has
	for i, o := range objs {
		// checking if its a CRD the cluster has, if not theres nothing to compare
		if live[i] == nil || collisionGroup(o) != CollisionCRD {
			continue
		}
		want, have := servedVersions(o), servedVersions(live[i])
		// checking if they serve the same versions, if so theres no gap
		if slices.Equal(want, have) {
			continue
		}
		out = append(out, CRDVersions{Name: o.GetName(), Cluster: have, Export: want})
	}
	slices.SortFunc(out, func(a, b CRDVersions) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// notApplied takes the check's results and tells if some of the export isnt in the cluster yet, as collisions counts it
func notApplied(diffs []*Diff) bool {
	return slices.ContainsFunc(diffs, func(d *Diff) bool { return d != nil && (d.Kind == KindNotInCluster || d.Kind == KindNotServed) })
}

// builtinNamespaces are the namespaces Kubernetes creates in every cluster, they say nothing about what else the cluster runs
var builtinNamespaces = map[string]bool{"default": true, "kube-system": true, "kube-public": true, "kube-node-lease": true}

// namespacesGVR is the type unrelatedNamespaces lists
var namespacesGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}

// unrelatedNamespaces takes the export's objects and lists the cluster's namespaces the export doesnt have, besides the built-in ones, sorted
// it reads at most NamespaceReadCap namespaces, a cluster that cant list, a fake one in tests, or a list that fails gives back none, since this list only informs
func (v DryRunVerifier) unrelatedNamespaces(ctx context.Context, objs []*unstructured.Unstructured) []string {
	lister, ok := v.Cluster.(Lister)
	// checking if theres a way to list
	if !ok {
		return nil
	}
	ours := map[string]bool{}
	// noting every namespace the export has, as a Namespace object or the namespace of its objects
	for _, o := range objs {
		gvk := o.GroupVersionKind()
		// checking if its a Namespace, or namespaced
		switch {
		case gvk.Group == "" && gvk.Kind == "Namespace":
			ours[o.GetName()] = true
		case o.GetNamespace() != "":
			ours[o.GetNamespace()] = true
		}
	}
	var names []string
	cont, read := "", 0
	// reading the namespaces a page at a time, up to the cap
	for read < NamespaceReadCap {
		items, next, err := lister.List(ctx, namespacesGVR, "", listLimit, cont)
		// checking if the list failed, if so nothing is said about other namespaces
		if err != nil {
			return nil
		}
		read += len(items)
		// keeping each namespace the export doesnt have
		for _, ns := range items {
			if !ours[ns.GetName()] && !builtinNamespaces[ns.GetName()] {
				names = append(names, ns.GetName())
			}
		}
		// checking if this was the last page
		if next == "" {
			break
		}
		cont = next
	}
	slices.Sort(names)
	return names
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
