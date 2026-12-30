// tests reading the digests each workload's containers run from its Pods' status

package inventory

import (
	"reflect"
	"testing"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that Pods give their workload's digests, up through a ReplicaSet to its Deployment, init containers included, a rollout's two digests both kept,
// a bare Pod its own, and a Pod listed metadata-only, with no status, none
func TestRunningImages(t *testing.T) {
	yes := true
	owner := func(apiVersion, kind, name, uid string) []any {
		return []any{map[string]any{"apiVersion": apiVersion, "kind": kind, "name": name, "uid": uid, "controller": yes}}
	}
	pod := func(name string, owners []any, statuses ...map[string]any) *resource.Object {
		var st []any
		for _, s := range statuses {
			st = append(st, s)
		}
		meta := map[string]any{"name": name, "namespace": "shop", "uid": "pod-" + name}
		if owners != nil {
			meta["ownerReferences"] = owners
		}
		o := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": meta}
		if st != nil {
			o["status"] = map[string]any{"containerStatuses": st}
		}
		return obj(o)
	}
	status := func(name, id string) map[string]any { return map[string]any{"name": name, "imageID": id} }
	rs := obj(map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet",
		"metadata": map[string]any{"name": "web-7d9", "namespace": "shop", "uid": "rs-1", "ownerReferences": owner("apps/v1", "Deployment", "web", "dep-1")}})
	initPod := pod("web-7d9-b", owner("apps/v1", "ReplicaSet", "web-7d9", "rs-1"), status("web", "docker.io/acme/web@sha256:bbb"))
	initPod.Object["status"].(map[string]any)["initContainerStatuses"] = []any{status("migrate", "sha256:ccc")}
	got := RunningImages([]*resource.Object{
		rs,
		pod("web-7d9-a", owner("apps/v1", "ReplicaSet", "web-7d9", "rs-1"), status("web", "docker.io/acme/web@sha256:aaa")),
		initPod,
		pod("debug", nil, status("shell", "docker-pullable://busybox@sha256:ddd")),
		// metadata-only, no status
		pod("web-7d9-c", owner("apps/v1", "ReplicaSet", "web-7d9", "rs-1")),
		// an image ID with no digest, like an image built on the node
		pod("local", nil, status("app", "app:dev")),
	})
	want := []*snapshotv1alpha1.RunningImage{
		{Namespace: "shop", Kind: "Pod", Name: "debug", Container: "shell", Digests: []string{"sha256:ddd"}},
		{Namespace: "shop", Group: "apps", Kind: "Deployment", Name: "web", Container: "migrate", Digests: []string{"sha256:ccc"}},
		{Namespace: "shop", Group: "apps", Kind: "Deployment", Name: "web", Container: "web", Digests: []string{"sha256:aaa", "sha256:bbb"}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if g := got[i]; g.Namespace != want[i].Namespace || g.Group != want[i].Group || g.Kind != want[i].Kind || g.Name != want[i].Name ||
			g.Container != want[i].Container || !reflect.DeepEqual(g.Digests, want[i].Digests) {
			t.Errorf("%d: got %v, want %v", i, g, want[i])
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
