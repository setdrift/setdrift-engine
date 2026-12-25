// tests that the profile lists the node pools with their taints and pod ranges, and the GKE features that show only by their custom resource definitions

package profile

import (
	"reflect"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// poolNode builds a node in a GKE node pool with a pod range and taints, each taint as key, value and effect
func poolNode(pool, podCIDR string, taints ...[3]string) unstructured.Unstructured {
	var ts []any
	// going through the taints, a missing value leaves the key alone
	for _, t := range taints {
		m := map[string]any{"key": t[0], "effect": t[2]}
		// checking if the taint has a value
		if t[1] != "" {
			m["value"] = t[1]
		}
		ts = append(ts, m)
	}
	return unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "n", "labels": map[string]any{"cloud.google.com/gke-nodepool": pool}},
		"spec":     map[string]any{"podCIDR": podCIDR, "taints": ts},
	}}
}

// check that each pool gets the taints all its nodes carry, without the node lifecycle's own, and the range holding its nodes pod ranges, a pool on its own secondary range getting its own
func TestAddNodesPools(t *testing.T) {
	gpu := [3]string{"nvidia.com/gpu", "present", "NoSchedule"}
	p := AddNodes(nil, []unstructured.Unstructured{
		poolNode("default-pool", "10.4.0.0/24"),
		poolNode("default-pool", "10.4.1.0/24", [3]string{"node.kubernetes.io/unschedulable", "", "NoSchedule"}),
		// a pool with its own pod range, the second node being drained by the cluster autoscaler and holding a taint the first doesnt
		poolNode("gpu-pool", "10.8.0.0/24", gpu, [3]string{"dedicated", "ml", "NoExecute"}),
		poolNode("gpu-pool", "10.8.1.0/24", gpu, [3]string{"ToBeDeletedByClusterAutoscaler", "1735100000", "NoSchedule"}, [3]string{"shop/canary", "", "PreferNoSchedule"}),
		// a node with no pool label is in no pool
		{Object: map[string]any{"metadata": map[string]any{"name": "n"}, "spec": map[string]any{"podCIDR": "10.9.0.0/24"}}},
	})
	want := []*snapshotv1alpha1.ProfileNodePool{
		{Name: "default-pool", PodCidrs: []string{"10.4.0.0/23"}},
		{Name: "gpu-pool", Taints: []string{"nvidia.com/gpu=present:NoSchedule"}, PodCidrs: []string{"10.8.0.0/23"}},
	}
	// checking if the pools came out as expected
	if !reflect.DeepEqual(p.NodePools, want) {
		t.Errorf("pools %v, want %v", p.NodePools, want)
	}
	// checking if the taint and the pool's pod range are listed with where they were found
	for _, e := range []string{"node pool gpu-pool taint nvidia.com/gpu=present:NoSchedule", "node pool gpu-pool pod ranges within 10.8.0.0/23"} {
		if !slices.ContainsFunc(p.Evidence, func(ev *snapshotv1alpha1.ProfileEvidence) bool { return ev.Value == e }) {
			t.Errorf("no evidence %q in %v", e, p.Evidence)
		}
	}
}

// check that Config Sync and Backup for GKE are listed from their custom resource definitions or their own objects, and an unrelated definition lists nothing
func TestBuildGKEFeatures(t *testing.T) {
	crd := func(name, group string) string {
		return `
apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: ` + name + `}
spec: {group: ` + group + `}
`
	}
	p := Build(objects(t,
		crd("rootsyncs.configsync.gke.io", "configsync.gke.io"),
		crd("protectedapplications.gkebackup.gke.io", "gkebackup.gke.io"),
		crd("orders.shop.acme.io", "shop.acme.io"),
	))
	var got []string
	// going over the components, each as role, name and where it was found
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name+" <- "+c.Workload)
	}
	want := []string{
		"backup backup-for-gke <- apiextensions.k8s.io/CustomResourceDefinition protectedapplications.gkebackup.gke.io",
		"gitops config-sync <- apiextensions.k8s.io/CustomResourceDefinition rootsyncs.configsync.gke.io",
	}
	// checking if each feature is listed once from its definition
	if !slices.Equal(got, want) {
		t.Errorf("components\n%v\nwant\n%v", got, want)
	}

	// an export of the shop's namespace, which reads their objects but not the definitions
	p = Build(objects(t, `
apiVersion: configsync.gke.io/v1beta1
kind: RepoSync
metadata: {name: repo-sync, namespace: shop}
`, `
apiVersion: gkebackup.gke.io/v1
kind: ProtectedApplication
metadata: {name: shop, namespace: shop}
`))
	got = nil
	for _, c := range p.Components {
		got = append(got, c.Role+" "+c.Name)
	}
	// checking if both are listed from the objects alone
	if !slices.Equal(got, []string{"backup backup-for-gke", "gitops config-sync"}) {
		t.Errorf("components from objects %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
