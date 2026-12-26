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

// collisions takes the export's objects, the live ones and the check's results, and gives back what the cluster already has of the export before its applied
// its only for a cluster other than the export's own, and only while some of the export isnt in it yet, after a full restore every object is there by the restore
// it also tells if none of the export is in the cluster, a new cluster where applying overwrites nothing
func (v DryRunVerifier) collisions(objs, live []*unstructured.Unstructured, diffs []*Diff) (found []Collision, none bool) {
	// checking if this is the export's own cluster, or it isnt known, if so nothing collides
	if !v.OtherCluster {
		return nil, false
	}
	missing, there := 0, 0
	// counting the objects not in the cluster yet and the ones it has
	for i := range objs {
		// checking if the object was read, or why not
		switch {
		case live[i] != nil:
			there++
		case diffs[i] != nil && (diffs[i].Kind == KindNotInCluster || diffs[i].Kind == KindNotServed):
			missing++
		}
	}
	// checking if every object is in the cluster, if so the export is applied here and differences are the usual ones
	if missing == 0 {
		return nil, false
	}
	// checking if none of the export is in the cluster, if so theres nothing to collide with
	if there == 0 {
		return nil, true
	}
	// going through each object the cluster has
	for i, o := range objs {
		// checking if the cluster doesnt have it, if so its not a collision
		if live[i] == nil {
			continue
		}
		g := collisionGroup(o)
		// checking if applying would change it, a resource that couldnt be checked tells nothing either way
		changes := diffs[i] != nil && diffs[i].Kind != KindNotChecked
		// checking if its an object with the same contents, if so applying leaves it as it is, a namespace stays listed since the export's objects go in beside what it holds
		if !changes && g != CollisionNamespace {
			continue
		}
		name := o.GetName()
		// checking if its namespaced, if so the name has its namespace
		if ns := o.GetNamespace(); ns != "" {
			name = ns + "/" + name
		}
		found = append(found, Collision{Ref: Ref(o), Group: g, Name: name, Changes: changes})
	}
	// sorting by group in report order, then by ref, so the report reads the same every run
	slices.SortFunc(found, func(a, b Collision) int {
		// checking if the groups differ, if so the group order decides
		if d := slices.Index(CollisionGroups, a.Group) - slices.Index(CollisionGroups, b.Group); d != 0 {
			return d
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	return found, false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
