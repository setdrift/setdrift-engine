// keeps only the change on a platform's object someone changed, like an env var set on EKS's aws-node or a label on the default namespace
// provenance notes the platform's managers on the object, see markPlatformEdit in pkg/provenance/provenance.go, and the fields only they own go
// what's left is what was changed since, which a server-side apply merges into the new cluster's own object rather than replacing it

package normalize

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// PlatformEditOnly is the code of the finding on a platform's object exported as the change alone, its names are the paths of the fields kept, never their values
const PlatformEditOnly = "PLATFORM_EDIT_ONLY"

// builtinNamespaces are the namespaces Kubernetes creates in every cluster, the same as provenance's
var builtinNamespaces = map[string]bool{"default": true, "kube-system": true, "kube-public": true, "kube-node-lease": true}

// editControllers takes the controller managers and o, and gives back the managers whose fields are removed from o, with the platform's when provenance noted them
func editControllers(controllers map[string]bool, o *resource.Object) map[string]bool {
	// checking if provenance noted no platform managers, if so its the usual controllers
	if len(o.PlatformManagers) == 0 {
		return controllers
	}
	both := maps.Clone(controllers)
	maps.Copy(both, o.PlatformManagers)
	return both
}

// platformEdit takes o once its normalized and, when its a platform's object exported as the change, trims a built-in namespace to its metadata and adds the finding naming the fields kept
// a built-in namespace keeps only its name, labels and annotations, the new cluster has its own namespace and the export only adds to it
// an object pruneControllerFields kept whole, its CONTROLLER_CREATED finding says so, gets no finding, its not the change alone
func platformEdit(o *resource.Object) {
	// checking if provenance noted no platform managers, if so its not a platform's object someone changed
	if len(o.PlatformManagers) == 0 {
		return
	}
	// checking if pruneControllerFields kept it whole, if so the export carries the whole object
	if slices.ContainsFunc(o.Findings, func(f *snapshotv1alpha1.Finding) bool { return f.GetCode() == "CONTROLLER_CREATED" }) {
		return
	}
	// invoking dropCABundles to remove any CA bundle left, a change to a platform's webhook carries none, the bundle is the source cluster's CA and the new cluster has its own, its defined in defaults.go
	dropCABundles(o)
	// going through each webhook, removing a client config the bundle was all of, the change never set it
	for _, w := range items(o.Object, "webhooks") {
		if c, ok := w["clientConfig"].(map[string]any); ok && len(c) == 0 {
			delete(w, "clientConfig")
		}
	}
	// checking if its one of Kubernetes' own namespaces, if so only its metadata stays
	if o.GroupVersionKind().GroupKind() == namespaceGK && builtinNamespaces[o.GetName()] {
		meta, _ := o.Object["metadata"].(map[string]any)
		kept := map[string]any{"name": o.GetName()}
		// keeping the labels and annotations left
		for _, k := range []string{"labels", "annotations"} {
			if v, ok := meta[k]; ok {
				kept[k] = v
			}
		}
		o.Object = map[string]any{"apiVersion": o.GetAPIVersion(), "kind": o.GetKind(), "metadata": kept}
	}
	// invoking fieldPaths for the paths of the fields kept, its defined below
	paths := fieldPaths(o.Object)
	// invoking AddFinding to say the export carries only the change, its defined in pkg/resource/resource.go
	f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, PlatformEditOnly,
		"only the %s changed since the platform created it %s exported, the platform's own fields are left out; applied with --server-side, %s set on the new cluster's own object",
		// text.Plural and text.Choose word it, theyre defined in internal/text/text.go
		text.Plural(len(paths), "field", "fields"), text.Choose(len(paths) == 1, "is", "are"), text.Choose(len(paths) == 1, "it is", "they are"))
	f.Names = paths
	o.Findings = append(o.Findings, f)
}

// fieldPaths takes a manifest and gives back the path of each field it sets, sorted, leaving out the object's identity, apiVersion, kind, name and namespace
// a list item that is a map with a name is named by it, as containers[aws-node], other items by their place, values are never part of a path
func fieldPaths(obj map[string]any) []string {
	var out []string
	// walk adds the paths under v, at path p
	var walk func(p string, v any)
	walk = func(p string, v any) {
		switch n := v.(type) {
		case map[string]any:
			// checking if the map is empty, if so its a field of its own
			if len(n) == 0 {
				out = append(out, p)
				return
			}
			for _, k := range slices.Sorted(maps.Keys(n)) {
				walk(join(p, k), n[k])
			}
		case []any:
			// going over the items, by name when they have one
			for i, item := range n {
				key := fmt.Sprint(i)
				if m, ok := item.(map[string]any); ok {
					if name, ok := m["name"].(string); ok && name != "" {
						key = name
					}
				}
				walk(p+"["+key+"]", item)
			}
		default:
			out = append(out, p)
		}
	}
	// going over the top-level fields, leaving out the identity
	for _, k := range slices.Sorted(maps.Keys(obj)) {
		switch k {
		case "apiVersion", "kind":
			continue
		case "metadata":
			meta, _ := obj[k].(map[string]any)
			for _, mk := range slices.Sorted(maps.Keys(meta)) {
				if mk == "name" || mk == "namespace" {
					continue
				}
				walk("metadata."+mk, meta[mk])
			}
			continue
		}
		walk(k, obj[k])
	}
	// the name of a list item is its key field, so a path ending in it says only that the item is there
	return slices.DeleteFunc(out, func(p string) bool { return strings.HasSuffix(p, "].name") })
}

// join takes a path and a field name and gives back the field's path
func join(p, k string) string {
	if p == "" {
		return k
	}
	return p + "." + k
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
