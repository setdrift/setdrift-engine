// finds what a cluster the export isnt applied to yet already has of it, so the user decides before applying and nothing is overwritten silently
// a namespace already there, and an object of the same name with other contents, CRDs, webhooks and StorageClasses each listed apart

package verify

import (
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// CollisionGroup is what kind of object a Collision is, the report lists them by group
type CollisionGroup string

// the groups of Collision, in the order the report lists them
const (
	// CollisionNamespace is a Namespace already there, the export's objects would go in beside the ones it holds
	CollisionNamespace CollisionGroup = "namespace"
	// CollisionCRD is a CustomResourceDefinition already there with other contents
	CollisionCRD CollisionGroup = "crd"
	// CollisionWebhook is an admission webhook configuration already there with other contents
	CollisionWebhook CollisionGroup = "webhook"
	// CollisionStorageClass is a StorageClass already there with other contents
	CollisionStorageClass CollisionGroup = "storage-class"
	// CollisionObject is any other object already there with other contents
	CollisionObject CollisionGroup = "object"
)

// CollisionGroups lists the groups in the order the report prints them
var CollisionGroups = []CollisionGroup{CollisionNamespace, CollisionCRD, CollisionWebhook, CollisionStorageClass, CollisionObject}

// Collision is an object of the export a cluster has before the export is applied to it
type Collision struct {
	// Ref names the resource, as Ref in dryrun.go gives it
	Ref string `json:"ref"`
	// Group is what kind of object it is
	Group CollisionGroup `json:"group"`
	// Name is the object's name, with its namespace when it has one, for the shorter lists
	Name string `json:"name"`
	// Changes tells if applying the export would change it, a namespace with the same contents wouldnt
	Changes bool `json:"changes"`
	// Refused tells that the cluster refused the dry-run apply, like an immutable field, so applying would fail on it rather than change it
	Refused bool `json:"refused,omitempty"`
}

// collisionGroup takes an object and gives back its group
func collisionGroup(o *unstructured.Unstructured) CollisionGroup {
	gvk := o.GroupVersionKind()
	// checking which kind it is, the ones the report lists apart get their group, the rest are objects
	switch {
	case gvk.Group == "" && gvk.Kind == "Namespace":
		return CollisionNamespace
	case gvk.Group == "apiextensions.k8s.io" && gvk.Kind == "CustomResourceDefinition":
		return CollisionCRD
	case gvk.Group == "admissionregistration.k8s.io" && strings.HasSuffix(gvk.Kind, "WebhookConfiguration"):
		return CollisionWebhook
	case gvk.Group == "storage.k8s.io" && gvk.Kind == "StorageClass":
		return CollisionStorageClass
	}
	return CollisionObject
}

// targetState is what collisions found on a cluster the export isnt applied to yet
type targetState struct {
	// found are the objects already there, sorted by group and ref
	found []Collision
	// none tells that the cluster has none of the export, every object was read and isnt there
	none bool
	// unread counts the objects that couldnt be read, refused or failing, so nothing is known of them
	unread int
}

// collisions takes the export's objects, the live ones and the check's results, and gives back what the cluster already has of the export before its applied
// its only for a cluster other than the export's own, and only while some of the export isnt in it yet, after a full restore every object is there by the restore
// none is set only when every object was read and none is there, an object that couldnt be read leaves it unknown and is counted in unread
func (v DryRunVerifier) collisions(objs, live []*unstructured.Unstructured, diffs []*Diff) targetState {
	// checking if this is the export's own cluster, or it isnt known, if so nothing collides
	if !v.OtherCluster {
		return targetState{}
	}
	missing, there, unread := 0, 0, 0
	// counting the objects not in the cluster yet, the ones it has, and the ones that couldnt be read
	for i := range objs {
		// checking if the object was read, or why not
		switch {
		case live[i] != nil:
			there++
		case diffs[i] != nil && (diffs[i].Kind == KindNotInCluster || diffs[i].Kind == KindNotServed):
			missing++
		default:
			unread++
		}
	}
	// checking if every object is in the cluster, or couldnt be read, if so the export is taken as applied and differences are the usual ones
	if missing == 0 {
		return targetState{}
	}
	// checking if the cluster has none of the export that could be read, if so theres nothing to list, and none only when nothing was left unread
	if there == 0 {
		return targetState{none: unread == 0, unread: unread}
	}
	st := targetState{unread: unread}
	// usedNS are the namespaces holding an object of the export that differs from the cluster's, so the namespace was there before the restore
	usedNS := map[string]bool{}
	// going through each object the cluster has, the namespaces after, since they depend on what they hold
	for i, o := range objs {
		g := collisionGroup(o)
		// checking if the cluster doesnt have it, or its a namespace, if so its not listed here
		if live[i] == nil || g == CollisionNamespace {
			continue
		}
		// checking if applying leaves it as it is, or it couldnt be checked, if so its no collision
		if diffs[i] == nil || diffs[i].Kind == KindNotChecked {
			continue
		}
		refused := diffs[i].Kind == KindRejected
		st.found = append(st.found, collision(o, g, !refused, refused))
		// checking if its in a namespace, if so that namespace was there before
		if ns := o.GetNamespace(); ns != "" {
			usedNS[o.GetNamespace()] = true
		}
	}
	// going through the namespaces the cluster has
	for i, o := range objs {
		// checking if its a namespace the cluster has, if not its done above or missing
		if live[i] == nil || collisionGroup(o) != CollisionNamespace {
			continue
		}
		changes := diffs[i] != nil && diffs[i].Kind != KindNotChecked
		// checking if it was there before any restore, it differs, holds an object of the export that differs, or was created before the export was taken
		// a namespace the restore made, unchanged with only clean objects of the export in it, isnt one
		created := live[i].GetCreationTimestamp().Time
		before := !v.ExportedAt.IsZero() && !created.IsZero() && created.Before(v.ExportedAt)
		if changes || usedNS[o.GetName()] || before {
			st.found = append(st.found, collision(o, CollisionNamespace, changes && diffs[i].Kind != KindRejected, diffs[i] != nil && diffs[i].Kind == KindRejected))
		}
	}
	// sorting by group in report order, then by ref, so the report reads the same every run
	slices.SortFunc(st.found, func(a, b Collision) int {
		// checking if the groups differ, if so the group order decides
		if d := slices.Index(CollisionGroups, a.Group) - slices.Index(CollisionGroups, b.Group); d != 0 {
			return d
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	return st
}

// collision takes an object, its group and whether applying would change it or the cluster refused the dry-run, and builds its Collision
func collision(o *unstructured.Unstructured, g CollisionGroup, changes, refused bool) Collision {
	name := o.GetName()
	// checking if its namespaced, if so the name has its namespace
	if ns := o.GetNamespace(); ns != "" {
		name = ns + "/" + name
	}
	return Collision{Ref: Ref(o), Group: g, Name: name, Changes: changes, Refused: refused}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
