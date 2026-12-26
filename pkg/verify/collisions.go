// finds what a cluster the export isnt applied to yet already has of it, so the user decides before applying and nothing is overwritten silently
// a namespace already there, and an object of the same name with other contents, CRDs, webhooks and StorageClasses each listed apart

package verify

import (
	"context"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	owners "setdrift.io/setdrift-engine/pkg/ownership"
	"setdrift.io/setdrift-engine/pkg/resource"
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
func (v DryRunVerifier) collisions(ctx context.Context, objs, live []*unstructured.Unstructured, diffs []*Diff) targetState {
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
	var keep []int
	var check []string
	// going through the namespaces the cluster has, a namespace that differs or holds an object of the export that differs was there before the restore
	for i, o := range objs {
		// checking if its a namespace the cluster has, if not its done above or missing
		if live[i] == nil || collisionGroup(o) != CollisionNamespace {
			continue
		}
		// checking if it differs or holds an object that differs, if so its listed, otherwise whats in it decides
		if (diffs[i] != nil && diffs[i].Kind != KindNotChecked) || usedNS[o.GetName()] {
			keep = append(keep, i)
			continue
		}
		check = append(check, o.GetName())
	}
	// invoking foreignNamespaces to find the namespaces holding objects the export doesnt have, so they were there before the restore, its defined below
	// a namespace holding only clean objects of the export is the restore's, part way or whole, and isnt listed
	foreign := v.foreignNamespaces(ctx, check, objs)
	// going through the namespaces again, listing each one that differs, holds a differing object or holds someone else's
	for i, o := range objs {
		// checking if its a namespace the cluster has, listed above or holding objects the export doesnt have
		if live[i] == nil || collisionGroup(o) != CollisionNamespace || !(slices.Contains(keep, i) || foreign[o.GetName()]) {
			continue
		}
		changes := diffs[i] != nil && diffs[i].Kind != KindNotChecked
		refused := diffs[i] != nil && diffs[i].Kind == KindRejected
		st.found = append(st.found, collision(o, CollisionNamespace, changes && !refused, refused))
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

// listLimit is how many objects of one type in one namespace foreignNamespaces reads, one page, enough to find one the export doesnt have
const listLimit = 500

// configMaps is the type foreignNamespaces always lists, the one a team most often has in a namespace, even when the export has none
var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// foreignNamespaces takes the namespaces to look in and the export's objects, and gives back the ones holding an object the export doesnt have, so they were there before any restore of it
// it lists, in each namespace, ConfigMaps and every type the export has there, one page each, so it makes no more calls than verify's Gets plus one per namespace, and only reads
// Secrets arent listed, a list would read their values, and objects the cluster generates, like kube-root-ca.crt, or that have a controller owner, like a ReplicaSet, arent counted
// a namespace whose list fails is taken as holding objects the export doesnt have, since it cant be told apart, and a cluster that cant list, a fake one in tests, finds none
func (v DryRunVerifier) foreignNamespaces(ctx context.Context, namespaces []string, objs []*unstructured.Unstructured) map[string]bool {
	foreign := map[string]bool{}
	lister, ok := v.Cluster.(Lister)
	// checking if theres anything to look in and a way to look, if not none is found
	if !ok || len(namespaces) == 0 {
		return foreign
	}
	// types are the types to list in each namespace, exported names the export's objects by type, namespace and name
	types := map[string][]schema.GroupVersionResource{}
	exported := map[string]bool{}
	// kinds names each type's kind, set on what a list gives back so the generated rules read it
	kinds := map[schema.GroupVersionResource]schema.GroupVersionKind{configMaps: {Version: "v1", Kind: "ConfigMap"}}
	// starting each namespace with ConfigMaps
	for _, ns := range namespaces {
		types[ns] = []schema.GroupVersionResource{configMaps}
	}
	// going through the export's objects for the types it has in each namespace
	for _, o := range objs {
		ns := o.GetNamespace()
		// checking if its in a namespace being looked in
		if _, ok := types[ns]; !ok || ns == "" {
			continue
		}
		gvk := o.GroupVersionKind()
		mapping, err := v.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		// checking if the cluster doesnt serve the type, if so it has none of them to list
		if err != nil {
			continue
		}
		gvr := mapping.Resource
		kinds[gvr] = gvk
		exported[gvk.GroupKind().String()+"/"+ns+"/"+o.GetName()] = true
		// checking if its a Secret, or the type is listed already, if so its not added
		if (gvr.Group == "" && gvr.Resource == "secrets") || slices.Contains(types[ns], gvr) {
			continue
		}
		types[ns] = append(types[ns], gvr)
	}
	var mu sync.Mutex
	// listed holds each namespace's objects, read, and failed the namespaces a list failed in
	listed := map[string][]*resource.Object{}
	failed := map[string]bool{}
	n := v.Concurrency
	// checking if no concurrency was set, if so 8 lists run at once
	if n <= 0 {
		n = 8
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(n)
	// listing each type in each namespace in its own goroutine
	for _, ns := range namespaces {
		for _, gvr := range types[ns] {
			g.Go(func() error {
				// invoking List to read the type's objects in the namespace, its defined in dryrun.go for the real cluster
				items, err := lister.List(gctx, gvr, ns, listLimit)
				mu.Lock()
				defer mu.Unlock()
				// checking if the list failed, if so the namespace cant be told apart from one holding someone else's objects
				if err != nil {
					failed[ns] = true
					return nil
				}
				// going through what was read, setting its kind, a list may leave it out
				for i := range items {
					u := &items[i]
					u.SetGroupVersionKind(kinds[gvr])
					listed[ns] = append(listed[ns], resource.New(u))
				}
				return nil
			})
		}
	}
	// waiting for the lists, none gives back an error
	_ = g.Wait()
	// going through each namespace, its objects with the generated ones and the children dropped
	for _, ns := range namespaces {
		// checking if a list failed in it, if so its taken as holding someone else's
		if failed[ns] {
			foreign[ns] = true
			continue
		}
		// invoking Process to drop what the cluster generates and the children of what was read, as export does, its defined in pkg/ownership/ownership.go
		kept, _, _ := owners.ControllerOwnerResolver{}.Process(ctx, listed[ns])
		// going through what's left for an object the export doesnt have
		for _, o := range kept {
			// checking if it has a controller owner, if so the owner carries it, or its one of the export's
			if metav1.GetControllerOfNoCopy(o) != nil || exported[o.GroupVersionKind().GroupKind().String()+"/"+ns+"/"+o.GetName()] {
				continue
			}
			foreign[ns] = true
			break
		}
	}
	return foreign
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
