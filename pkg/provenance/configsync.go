// tells Config Sync's objects apart, what it syncs from Git, which is its RootSync's or RepoSync's, and what GKE installs to run it, which is the platform's
// GKE installs Config Sync and the fleet's agents from the fleet's configuration, so a new GKE cluster in the fleet gets them again, and theyre left out of the export like GKE's add-ons
// what was seen is from a GKE 1.37 cluster with Config Sync turned on from the fleet (2026-12-25)

package provenance

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the label and annotations Config Sync puts on every object it syncs from Git, as seen on what a RootSync and a RepoSync synced
const (
	// configSyncManagedBy is the managed-by label's value on what Config Sync syncs
	configSyncManagedBy = "configmanagement.gke.io"
	// configSyncResourceID is the annotation naming the object in Config Sync's records, only on what it syncs
	configSyncResourceID = "configsync.gke.io/resource-id"
	// configSyncInventory is the annotation naming the RootSync or RepoSync that syncs the object, as namespace_name
	configSyncInventory = "config.k8s.io/owning-inventory"
	// configSyncSourcePath is the annotation naming the file in the repository the object came from
	configSyncSourcePath = "configmanagement.gke.io/source-path"
)

// configSyncGroup is the API group of Config Sync's RootSync and RepoSync
const configSyncGroup = "configsync.gke.io"

// configSyncNamespace is where every RootSync lives, a RepoSync lives in the namespace it syncs
const configSyncNamespace = "config-management-system"

// configSyncKind takes a sync as namespace/name and tells if its a RootSync or a RepoSync, from its namespace
func configSyncKind(sync string) string {
	// checking if its in Config Sync's own namespace, if so its a RootSync
	if ns, _, _ := strings.Cut(sync, "/"); ns == configSyncNamespace {
		return "RootSync"
	}
	return "RepoSync"
}

// configSyncRead takes the capture's read scope and a sync as namespace/name, and tells if the capture would have read it, so its absence means its gone
// its kind must have been listed, in its namespace too, and its namespace read, as a namespaced read or credentials refused Config Sync's kinds leave it out
// with no scope, as in a replay or a directory of manifests, or a snapshot from before listed types were recorded, it cant be told, so its false
func configSyncRead(scope *snapshotv1alpha1.ReadScope, sync string) bool {
	ns, _, _ := strings.Cut(sync, "/")
	// invoking configSyncKind for the kind to look for, its defined above
	kind := configSyncKind(sync)
	// checking if the kind was listed
	listed := false
	for _, t := range scope.GetListed() {
		if t.GetGroup() == configSyncGroup && t.GetKind() == kind {
			listed = true
		}
	}
	if !listed {
		return false
	}
	// checking if the namespace was read, a cluster read reads every namespace
	switch scope.GetMode() {
	case snapshot.ScopeCluster:
	case snapshot.ScopeNamespaces, snapshot.ScopeContextNamespace, snapshot.ScopeReadableNamespaces:
		if !slices.Contains(scope.GetNamespaces(), ns) {
			return false
		}
	default:
		return false
	}
	// checking if the kind, its group or the whole namespace couldnt be read there
	for _, u := range scope.GetUnread() {
		if u.GetNamespace() != "" && u.GetNamespace() != ns {
			continue
		}
		if u.GetGroup() == configSyncGroup && (u.GetKind() == kind || u.GetKind() == "") || u.GetKind() == snapshot.UnreadAllKinds {
			return false
		}
	}
	return true
}

// configSyncEvidence takes o and gives back the RootSync or RepoSync that syncs it from Git, as namespace/name, and the evidence, or nil evidence
// all three of Config Sync's markers must be there, the managed-by label, the resource id and the inventory naming a RootSync or RepoSync
// Config Sync's own inventory records, its ResourceGroups, carry the label but not the resource id, so theyre not counted as synced
func configSyncEvidence(o *resource.Object) (string, map[string]string) {
	labels, ann := o.GetLabels(), o.GetAnnotations()
	// checking if the managed-by label and the resource id are Config Sync's
	if labels[managedByLabel] != configSyncManagedBy || ann[configSyncResourceID] == "" {
		return "", nil
	}
	// checking if the inventory names a namespace and a name, a namespace never holds an underscore, so the first one splits them
	ns, name, ok := strings.Cut(ann[configSyncInventory], "_")
	if !ok || ns == "" || name == "" {
		return "", nil
	}
	ev := map[string]string{managedByLabel: configSyncManagedBy, configSyncInventory: ann[configSyncInventory]}
	// checking if the file it came from is named, if so its kept as evidence
	if p := ann[configSyncSourcePath]; p != "" {
		ev[configSyncSourcePath] = p
	}
	return ns + "/" + name, ev
}

// gkeHubWriters are field managers that are GKE's only on an object that carries the fleet's own labels, gkeHubLabels
// the fleet writes as Go-http-client, too common a name to trust anywhere else, and Config Sync's reconciler as configsync.gke.io, the same as on what it syncs from Git
var gkeHubWriters = map[string]bool{"Go-http-client": true, "configsync.gke.io": true}

// gkeHubCRDGroups are the groups of the CRDs the fleet installs with no label of its own, written only as Go-http-client, configdelivery.gke.io's ConfigSync and anthos.gke.io's Entitlement
var gkeHubCRDGroups = map[string]bool{"configdelivery.gke.io": true, "anthos.gke.io": true}

// gkeHubLabels tells if o carries a label the fleet puts on what it installs, and gives it back as evidence
// the ConfigSync install's configdelivery.gke.io/configsync, the anthosconfigmanagement.googleapis.com managed-by on the ConfigSync object and the fleet's RootSync,
// and hub.gke.io/project and hub.gke.io/owner-feature on the RBAC of the fleet's features
func gkeHubLabels(o *resource.Object) map[string]string {
	labels := o.GetLabels()
	// checking the managed-by label first, its value is the fleet's
	if v := labels[managedByLabel]; v == "anthosconfigmanagement.googleapis.com" {
		return map[string]string{managedByLabel: v}
	}
	// going over the label keys only the fleet sets
	for _, k := range []string{"configdelivery.gke.io/configsync", "hub.gke.io/owner-feature", "hub.gke.io/project"} {
		if v, ok := labels[k]; ok {
			return map[string]string{k: v}
		}
	}
	return nil
}

// gkeConfigSyncEvidence gives back the evidence that GKE's fleet installed o, or nil, its checked only on a cluster confidently GKE, after onlyManagers
// an object the fleet labels is GKE's when its only writers are GKE's and gkeHubWriters, and so is a CRD of gkeHubCRDGroups
// an object Config Sync syncs from Git is never GKE's, its the RootSync's or RepoSync's, even in config-management-system
func gkeConfigSyncEvidence(o *resource.Object) map[string]string {
	// invoking configSyncEvidence and checking if Config Sync syncs it from Git, if so its not GKE's, its defined above
	if _, ev := configSyncEvidence(o); ev != nil {
		return nil
	}
	managers := gkeManagersIn(o.GetNamespace())
	// ours tells if a manager is GKE's or one of gkeHubWriters
	ours := func(m string) bool { return managers[m] || gkeHubWriters[m] }
	// mark is the fleet's label on it, or for a CRD of gkeHubCRDGroups its group
	mark := gkeHubLabels(o)
	if mark == nil && o.GroupVersionKind().Group == "apiextensions.k8s.io" && o.GroupVersionKind().Kind == "CustomResourceDefinition" {
		// checking if its a CRD of one of the fleet's groups
		if g, _, _ := unstructured.NestedString(o.Object, "spec", "group"); gkeHubCRDGroups[g] {
			mark = map[string]string{"crd": o.GetName()}
		}
	}
	if mark == nil {
		return nil
	}
	// invoking writers to list who wrote the object, checking if no one did or anyone isnt GKE's, its defined in provenance.go
	w := writers(o)
	if len(w) == 0 {
		return nil
	}
	for _, m := range w {
		if !ours(m) {
			return nil
		}
	}
	mark["managedFields"] = strings.Join(w, ",")
	return mark
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
