// finds what a cluster the export isnt applied to yet already has of it, so the user decides before applying and nothing is overwritten silently
// a namespace already there, and an object of the same name with other contents, CRDs, webhooks and StorageClasses each listed apart

package verify

import (
	"context"
	"slices"
	"strings"
	"sync"

	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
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
	// Unlisted tells that the credentials may not list a namespace's contents, so its listed in case it holds objects the export doesnt have
	Unlisted bool `json:"unlisted,omitempty"`
	// ListFailed tells that listing a namespace's contents failed for another reason, like a timeout, so its listed for the same reason
	ListFailed bool `json:"listFailed,omitempty"`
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
	// partly are the namespaces whose contents were read only up to NamespaceReadCap, with nothing found the export doesnt have
	partly []string
}

// collisions takes the export's objects, the live ones and the check's results, and gives back what the cluster already has of the export before its applied
// its only for a cluster other than the export's own, and only while some of the export isnt in it yet, after a full restore every object is there by the restore
// none is set only when every object was read and none is there, an object that couldnt be read leaves it unknown and is counted in unread
// it gives back an error only when the run is cancelled while namespaces are being listed
func (v DryRunVerifier) collisions(ctx context.Context, objs, live []*unstructured.Unstructured, diffs []*Diff) (targetState, error) {
	// checking if this is the export's own cluster, or it isnt known, if so nothing collides
	if !v.OtherCluster {
		return targetState{}, nil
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
		return targetState{}, nil
	}
	// checking if the cluster has none of the export that could be read, if so theres nothing to list, and none only when nothing was left unread
	if there == 0 {
		return targetState{none: unread == 0, unread: unread}, nil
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
	// invoking namespaceContents to tell for each namespace whether it holds objects the export doesnt have, couldnt be listed, or was read only in part, its defined below
	// a namespace holding only clean objects of the export is the restore's, part way or whole, and isnt listed
	contents, err := v.namespaceContents(ctx, check, objs)
	// checking if the run was cancelled while listing, if so theres nothing to tell
	if err != nil {
		return targetState{}, err
	}
	// going through the namespaces again, listing each one that differs, holds a differing object or holds someone else's
	for i, o := range objs {
		// checking if its a namespace the cluster has, listed above or holding objects the export doesnt have
		if live[i] == nil || collisionGroup(o) != CollisionNamespace {
			continue
		}
		c := contents[o.GetName()]
		// checking if it was only partly read, if so its noted and not listed, nothing found in it is someone else's
		if c == nsPartly {
			st.partly = append(st.partly, o.GetName())
			continue
		}
		// checking if its listed above, or holds someone else's objects or couldnt be listed
		if !slices.Contains(keep, i) && c != nsForeign && c != nsUnlisted && c != nsListFailed {
			continue
		}
		changes := diffs[i] != nil && diffs[i].Kind != KindNotChecked
		refused := diffs[i] != nil && diffs[i].Kind == KindRejected
		col := collision(o, CollisionNamespace, changes && !refused, refused)
		col.Unlisted = !slices.Contains(keep, i) && c == nsUnlisted
		col.ListFailed = !slices.Contains(keep, i) && c == nsListFailed
		st.found = append(st.found, col)
	}
	slices.Sort(st.partly)
	// sorting by group in report order, then by ref, so the report reads the same every run
	slices.SortFunc(st.found, func(a, b Collision) int {
		// checking if the groups differ, if so the group order decides
		if d := slices.Index(CollisionGroups, a.Group) - slices.Index(CollisionGroups, b.Group); d != 0 {
			return d
		}
		return strings.Compare(a.Ref, b.Ref)
	})
	return st, nil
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

// listLimit is how many objects one page of a list holds
const listLimit = 500

// NamespaceReadCap is how many objects verify reads in one namespace in one namespace at most, over every type and page, so a namespace with many objects keeps the run short
const NamespaceReadCap = 5000

// configMaps is the type namespaceContents always lists, the one a team most often has in a namespace, even when the export has none
var configMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

// nsContents is what namespaceContents found in a namespace
type nsContents int

// what a namespace can hold, as namespaceContents tells it
const (
	// nsOurs is a namespace holding only the export's objects, or one that wasnt looked in
	nsOurs nsContents = iota
	// nsForeign is a namespace holding an object the export doesnt have
	nsForeign
	// nsUnlisted is a namespace whose contents the credentials may not list
	nsUnlisted
	// nsListFailed is a namespace whose list failed for another reason, like a timeout or a server error
	nsListFailed
	// nsPartly is a namespace read up to NamespaceReadCap with nothing found the export doesnt have
	nsPartly
)

// namespaceContents takes the namespaces to look in and the export's objects, and tells for each whether it holds an object the export doesnt have, so it was there before any restore of it
// it lists, in each namespace, ConfigMaps and every type the export has there, page by page and only reading, and stops at the first object the export doesnt have
// Secrets are never listed, a list would read their values, and objects the cluster generates, like kube-root-ca.crt, or that have a controller owner, like a ReplicaSet, arent counted
// a cluster that cant list, a fake one in tests, is taken as having only the export's objects
// it gives back the run's error when its cancelled, rather than every namespace as unlisted
func (v DryRunVerifier) namespaceContents(ctx context.Context, namespaces []string, objs []*unstructured.Unstructured) (map[string]nsContents, error) {
	out := map[string]nsContents{}
	lister, ok := v.Cluster.(Lister)
	// checking if theres anything to look in and a way to look, if not none is found
	if !ok || len(namespaces) == 0 {
		return out, nil
	}
	// types are the types to list in each namespace, own the export's objects in it, exported their names by kind, namespace and name
	types := map[string][]schema.GroupVersionResource{}
	own := map[string][]*unstructured.Unstructured{}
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
		exported[gvk.GroupKind().String()+"/"+ns+"/"+o.GetName()] = true
		own[ns] = append(own[ns], o)
		mapping, err := v.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		// checking if the cluster doesnt serve the type, if so it has none of them to list
		if err != nil {
			continue
		}
		gvr := mapping.Resource
		kinds[gvr] = gvk
		// checking if its a Secret, or the type is listed already, if so its not added
		if (gvr.Group == "" && gvr.Resource == "secrets") || slices.Contains(types[ns], gvr) {
			continue
		}
		types[ns] = append(types[ns], gvr)
	}
	var mu sync.Mutex
	n := v.Concurrency
	// checking if no concurrency was set, if so 8 namespaces are looked in at once
	if n <= 0 {
		n = 8
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(n)
	// looking in each namespace in its own goroutine, its types and pages one after another so it stops at the first object found
	for _, ns := range namespaces {
		g.Go(func() error {
			// invoking oneNamespace to look in it, its defined below
			c := oneNamespace(gctx, lister, ns, types[ns], kinds, own[ns], exported)
			mu.Lock()
			out[ns] = c
			mu.Unlock()
			return nil
		})
	}
	// waiting for every namespace, none gives back an error
	_ = g.Wait()
	// checking if the run was cancelled, if so the lists that failed say nothing about the namespaces
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// oneNamespace takes a namespace, the types to list in it, their kinds, the export's objects in it and their names, and tells what it holds, reading a page at a time and keeping none of them
func oneNamespace(ctx context.Context, lister Lister, ns string, types []schema.GroupVersionResource, kinds map[schema.GroupVersionResource]schema.GroupVersionKind,
	own []*unstructured.Unstructured, exported map[string]bool) nsContents {
	read := 0
	// going through each type, page by page
	for _, gvr := range types {
		cont := ""
		restarted := false
		for {
			// checking if the cap is reached, if so the namespace is only partly read
			if read >= NamespaceReadCap {
				return nsPartly
			}
			// invoking List to read one page, its defined in dryrun.go for the real cluster
			items, next, err := lister.List(ctx, gvr, ns, listLimit, cont)
			// checking if the list failed, if so the namespace cant be told apart from one holding someone else's objects
			switch {
			case err != nil && (apierrors.IsResourceExpired(err) || apierrors.IsGone(err)) && cont != "" && !restarted:
				// the continue token expired, 410 Gone, so the type's list starts again from the first page, once
				cont, restarted = "", true
				continue
			case err != nil && apierrors.IsForbidden(err):
				return nsUnlisted
			case err != nil:
				return nsListFailed
			}
			read += len(items)
			// invoking foreignIn to look for an object the export doesnt have on this page, its defined below
			if foreignIn(ctx, items, kinds[gvr], own, exported) {
				return nsForeign
			}
			// checking if this was the last page
			if next == "" {
				break
			}
			cont = next
		}
	}
	return nsOurs
}

// foreignIn takes a page of listed objects, their kind, the export's objects in the namespace and their names, and tells if one of the page's is neither the export's, generated by the cluster, nor owned by a controller
// the export's own objects go in with the page, so a rule that looks at other objects, like a StatefulSet's claims, sees them
func foreignIn(ctx context.Context, items []unstructured.Unstructured, gvk schema.GroupVersionKind, own []*unstructured.Unstructured, exported map[string]bool) bool {
	all := make([]*resource.Object, 0, len(items)+len(own))
	page := map[*resource.Object]bool{}
	// wrapping each listed object, its kind set, since a list may leave it out
	for i := range items {
		u := &items[i]
		u.SetGroupVersionKind(gvk)
		o := resource.New(u)
		page[o] = true
		all = append(all, o)
	}
	// adding the export's objects, wrapped but not copied, Process only reads the manifests
	for _, o := range own {
		all = append(all, resource.New(o))
	}
	// invoking Process to drop what the cluster generates and the children of what's here, as export does, its defined in pkg/ownership/ownership.go
	kept, _, _ := owners.ControllerOwnerResolver{}.Process(ctx, all)
	// going through what's left of the page for an object the export doesnt have
	for _, o := range kept {
		// checking if its from the page and has no controller owner and isnt one of the export's
		if page[o] && metav1.GetControllerOfNoCopy(o) == nil && !exported[o.GroupVersionKind().GroupKind().String()+"/"+o.GetNamespace()+"/"+o.GetName()] {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
