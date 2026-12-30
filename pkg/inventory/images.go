// reads the image digests each workload's containers run from its Pods' status, so diff can tell two images with one tag apart

package inventory

import (
	"cmp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// maxOwnerHops caps how far up the controller owners a Pod is followed, a Pod's ReplicaSet's Deployment or a Pod's Job's CronJob is two
const maxOwnerHops = 4

// RunningImages takes the collected objects and gives back the digests each workload's containers run, read from status.containerStatuses[].imageID
// only a Pod listed in full has a status, a metadata-only one, the default for Pods a controller owns, gives none, so its empty unless export --full-list read them
func RunningImages(objs []*resource.Object) []*snapshotv1alpha1.RunningImage {
	byUID := map[types.UID]*resource.Object{}
	for _, o := range objs {
		byUID[o.GetUID()] = o
	}
	type key struct{ ns, group, kind, name, container string }
	digests := map[key]map[string]bool{}
	for _, o := range objs {
		// checking if its a Pod, the only kind whose status names what runs
		if gvk := o.GroupVersionKind(); gvk.Group != "" || gvk.Kind != "Pod" {
			continue
		}
		// invoking workloadOf for the controller at the top of the Pod's owners, its defined below
		group, kind, name := workloadOf(o, byUID)
		for _, list := range []string{"initContainerStatuses", "containerStatuses"} {
			statuses, _, _ := unstructured.NestedSlice(o.Object, "status", list)
			for _, st := range statuses {
				m, _ := st.(map[string]any)
				c, _ := m["name"].(string)
				id, _ := m["imageID"].(string)
				// invoking digestOf for the sha256 digest the image ID ends in, its defined below
				d := digestOf(id)
				if c == "" || d == "" {
					continue
				}
				k := key{o.GetNamespace(), group, kind, name, c}
				if digests[k] == nil {
					digests[k] = map[string]bool{}
				}
				digests[k][d] = true
			}
		}
	}
	out := make([]*snapshotv1alpha1.RunningImage, 0, len(digests))
	for k, ds := range digests {
		var list []string
		for d := range ds {
			list = append(list, d)
		}
		slices.Sort(list)
		out = append(out, &snapshotv1alpha1.RunningImage{Namespace: k.ns, Group: k.group, Kind: k.kind, Name: k.name, Container: k.container, Digests: list})
	}
	// sorting so the inventory comes out the same every run
	slices.SortFunc(out, func(a, b *snapshotv1alpha1.RunningImage) int {
		return cmp.Or(strings.Compare(a.Namespace, b.Namespace), strings.Compare(a.Group, b.Group), strings.Compare(a.Kind, b.Kind),
			strings.Compare(a.Name, b.Name), strings.Compare(a.Container, b.Container))
	})
	return out
}

// workloadOf takes a Pod and the objects by uid, and gives back the group, kind and name of the controller at the top of its owners, the Pod itself when none owns it
// an owner that wasnt collected is still named from the reference, so a Pod of a ReplicaSet the export didnt read is that ReplicaSet's
func workloadOf(pod *resource.Object, byUID map[types.UID]*resource.Object) (group, kind, name string) {
	group, kind, name = "", "Pod", pod.GetName()
	cur := pod.Unstructured
	for range maxOwnerHops {
		var owner *schema.GroupVersionKind
		var ownerName string
		var uid types.UID
		for _, ref := range cur.GetOwnerReferences() {
			// checking if its the controller owner, the one that made it
			if ref.Controller != nil && *ref.Controller {
				gv, _ := schema.ParseGroupVersion(ref.APIVersion)
				gvk := gv.WithKind(ref.Kind)
				owner, ownerName, uid = &gvk, ref.Name, ref.UID
			}
		}
		if owner == nil {
			return group, kind, name
		}
		group, kind, name = owner.Group, owner.Kind, ownerName
		next := byUID[uid]
		// checking if the owner wasnt collected, if so its the top that can be seen
		if next == nil {
			return group, kind, name
		}
		cur = next.Unstructured
	}
	return group, kind, name
}

// digestOf takes a container status's imageID, like docker.io/library/nginx@sha256:..., and gives back its sha256 digest, empty when it holds none
func digestOf(id string) string {
	i := strings.Index(id, "sha256:")
	if i < 0 {
		return ""
	}
	return id[i:]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
