// tests that the profile lists the node pools with their taints and pod ranges, and the GKE features that show only by their custom resource definitions

package profile

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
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

// check that a pool is spot only when all its nodes carry a spot label, on each cloud, and the label shows in the evidence
func TestAddNodesPoolsSpot(t *testing.T) {
	node := func(labels map[string]any) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": "n", "labels": labels}}}
	}
	p := AddNodes(nil, []unstructured.Unstructured{
		// an EKS managed node group of Spot nodes, labeled and not tainted
		node(map[string]any{"eks.amazonaws.com/nodegroup": "batch-spot", "eks.amazonaws.com/capacityType": "SPOT"}),
		node(map[string]any{"eks.amazonaws.com/nodegroup": "batch-spot", "eks.amazonaws.com/capacityType": "SPOT"}),
		// a Karpenter pool mixing spot and on-demand nodes, which isnt spot as a whole
		node(map[string]any{"karpenter.sh/nodepool": "general", "karpenter.sh/capacity-type": "spot"}),
		node(map[string]any{"karpenter.sh/nodepool": "general", "karpenter.sh/capacity-type": "on-demand"}),
		// an EKS on-demand node group
		node(map[string]any{"eks.amazonaws.com/nodegroup": "system", "eks.amazonaws.com/capacityType": "ON_DEMAND"}),
		// an AKS Spot pool, its label written Spot as one of Azure's guides has it
		node(map[string]any{"kubernetes.azure.com/agentpool": "spotpool", "kubernetes.azure.com/scalesetpriority": "Spot"}),
		// a GKE Spot pool
		node(map[string]any{"cloud.google.com/gke-nodepool": "spot", "cloud.google.com/gke-spot": "true"}),
		// a GKE preemptible pool, the older kind of spot
		node(map[string]any{"cloud.google.com/gke-nodepool": "preempt", "cloud.google.com/gke-preemptible": "true"}),
		// a Karpenter pool all spot for now, which could launch on-demand nodes next
		node(map[string]any{"karpenter.sh/nodepool": "flex", "karpenter.sh/capacity-type": "spot"}),
	})
	got := map[string]bool{}
	// going through the pools, each recording whether its spot even when it isnt, so a diff tells it from an old snapshot
	for _, np := range p.NodePools {
		if np.Spot == nil {
			t.Errorf("pool %s: spot not recorded", np.Name)
		}
		got[np.Name] = np.GetSpot()
	}
	want := map[string]bool{"batch-spot": true, "general": false, "system": false, "spotpool": true, "spot": true, "preempt": true, "flex": true}
	// checking if each pool is spot as expected
	if !reflect.DeepEqual(got, want) {
		t.Errorf("spot %v, want %v", got, want)
	}
	varies := map[string]bool{}
	for _, np := range p.NodePools {
		varies[np.Name] = np.GetSpotVaries()
	}
	// checking if the Karpenter pools vary, mixed or not, and the managed pools dont
	if want := map[string]bool{"batch-spot": false, "general": true, "system": false, "spotpool": false, "spot": false, "preempt": false, "flex": true}; !reflect.DeepEqual(varies, want) {
		t.Errorf("spot varies %v, want %v", varies, want)
	}
	// checking if a spot pool is listed with where it was found
	if !slices.ContainsFunc(p.Evidence, func(ev *snapshotv1alpha1.ProfileEvidence) bool { return ev.Value == "node pool batch-spot spot" }) {
		t.Errorf("no spot evidence in %v", p.Evidence)
	}
}

// check that the spot labels are the capability map's, so a platform's spot label added there is read here too
func TestSpotLabelsMatchCapability(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, pl := range m.Platforms {
		for _, s := range pl.Translate.Nodes.Spot {
			want[s.Key] = s.Value
		}
	}
	// checking if both list the same labels with the same values
	if !reflect.DeepEqual(spotLabels, want) {
		t.Errorf("spotLabels %v, the capability map has %v", spotLabels, want)
	}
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
		{Name: "default-pool", PodCidrs: []string{"10.4.0.0/23"}, Spot: proto.Bool(false), LabelsRead: true},
		{Name: "gpu-pool", Taints: []string{"nvidia.com/gpu=present:NoSchedule"}, PodCidrs: []string{"10.8.0.0/23"}, Spot: proto.Bool(false), LabelsRead: true},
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

// check that each pool gets the labels all its nodes carry with one value, without the ones Kubernetes and the platform set, in the shapes GKE, EKS and AKS nodes show
func TestAddNodesPoolLabels(t *testing.T) {
	node := func(name string, labels map[string]any) unstructured.Unstructured {
		return unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"name": name, "labels": labels}}}
	}
	// gke takes a pool, a node name, a zone and the labels people set, and gives the node with the labels GKE sets beside them, as the kept GKE snapshots show
	gke := func(pool, name, zone string, own map[string]any) unstructured.Unstructured {
		labels := map[string]any{
			"addon.gke.io/node-local-dns-ds-ready":   "true",
			"beta.kubernetes.io/arch":                "amd64",
			"beta.kubernetes.io/instance-type":       "e2-standard-2",
			"cloud.google.com/gke-boot-disk":         "pd-balanced",
			"cloud.google.com/gke-nodepool":          pool,
			"cloud.google.com/gke-os-distribution":   "cos",
			"cloud.google.com/machine-family":        "e2",
			"disk-type.gke.io/pd-ssd":                "true",
			"failure-domain.beta.kubernetes.io/zone": zone,
			"iam.gke.io/gke-metadata-server-enabled": "true",
			"kubernetes.io/hostname":                 name,
			"node.kubernetes.io/instance-type":       "e2-standard-2",
			"topology.gke.io/zone":                   zone,
			"topology.kubernetes.io/region":          "us-central1",
			"topology.kubernetes.io/zone":            zone,
		}
		for k, v := range own {
			labels[k] = v
		}
		return node(name, labels)
	}
	p := AddNodes(nil, []unstructured.Unstructured{
		gke("default-pool", "gke-shop-default-pool-1a2b-x1", "us-central1-a", nil),
		gke("default-pool", "gke-shop-default-pool-1a2b-x2", "us-central1-b", nil),
		// a GPU pool whose nodes share the shop's labels, one node canary and the other not, so the canary label isnt the pool's
		gke("gpu", "gke-shop-gpu-3c4d-y1", "us-central1-a", map[string]any{"cloud.google.com/gke-accelerator": "nvidia-l4", "workload": "gpu", "shop.acme.io/team": "ml", "canary": "true"}),
		gke("gpu", "gke-shop-gpu-3c4d-y2", "us-central1-a", map[string]any{"cloud.google.com/gke-accelerator": "nvidia-l4", "workload": "gpu", "shop.acme.io/team": "ml", "canary": "false"}),
		// an EKS node group with eksctl's labels and the AWS ones
		node("ip-10-0-1-5", map[string]any{"eks.amazonaws.com/nodegroup": "batch", "alpha.eksctl.io/nodegroup-name": "batch", "topology.k8s.aws/zone-id": "use1-az1", "topology.ebs.csi.aws.com/zone": "us-east-1a", "k8s.io/cloud-provider-aws": "abc", "workload": "batch"}),
		// an AKS agent pool with the deprecated bare labels AKS still sets, the disk driver's zone and the labels NVIDIA's GPU feature discovery stamps, sku its own
		node("aks-shop-1", map[string]any{"kubernetes.azure.com/agentpool": "shop", "agentpool": "shop", "storageprofile": "managed", "storagetier": "Premium_LRS", "kubernetes.azure.com/mode": "user", "node-role.kubernetes.io/agent": "", "topology.disk.csi.azure.com/zone": "",
			"nvidia.com/gpu.present": "true", "nvidia.com/gpu.product": "NVIDIA-A100-80GB-PCIe", "nvidia.com/gpu.count": "1", "nvidia.com/gfd.timestamp": "1766700000", "workload": "web", "sku": "Standard_NC24ads_A100_v4"}),
	})
	got := map[string][]string{}
	// going through the pools, each saying its labels were read
	for _, np := range p.NodePools {
		if !np.GetLabelsRead() {
			t.Errorf("pool %s: labels not recorded as read", np.Name)
		}
		got[np.Name] = np.GetLabels()
	}
	want := map[string][]string{
		"default-pool": nil,
		"gpu":          {"shop.acme.io/team=ml", "workload=gpu"},
		"batch":        {"workload=batch"},
		"shop":         {"sku=Standard_NC24ads_A100_v4", "workload=web"},
	}
	// checking if each pool has only the labels people set that all its nodes carry
	if !reflect.DeepEqual(got, want) {
		t.Errorf("labels %v, want %v", got, want)
	}
	// checking if a label is listed with where it was found
	if !slices.ContainsFunc(p.Evidence, func(ev *snapshotv1alpha1.ProfileEvidence) bool { return ev.Value == "node pool gpu label workload=gpu" }) {
		t.Errorf("no label evidence in %v", p.Evidence)
	}
}

// check that a pool's labels and taints that look like secrets, by value or by key, are left out of the pool, the evidence and the README alike
func TestAddNodesPoolSecretLooking(t *testing.T) {
	token := "ghp_" + "0123456789abcdefghijklmnopqrstuvwxyz"
	random := "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
	aws := "AKIA" + "SHOPDEMO7KEY2345"
	labels := map[string]any{"cloud.google.com/gke-nodepool": "shop", "workload": "web", "shop.acme.io/token": token, "api-key": random, aws: "true"}
	n := unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "n", "labels": labels},
		"spec": map[string]any{"taints": []any{
			map[string]any{"key": "dedicated", "value": "web", "effect": "NoSchedule"},
			map[string]any{"key": "shop.acme.io/token", "value": token, "effect": "NoSchedule"},
			map[string]any{"key": aws, "effect": "NoExecute"},
		}},
	}}
	p := AddNodes(nil, []unstructured.Unstructured{n, n})
	// checking if only the ordinary label and taint are kept
	if len(p.NodePools) != 1 || !slices.Equal(p.NodePools[0].Labels, []string{"workload=web"}) || !slices.Equal(p.NodePools[0].Taints, []string{"dedicated=web:NoSchedule"}) {
		t.Fatalf("pools %v", p.NodePools)
	}
	// checking if none of the secret-looking values or keys shows in the evidence
	for _, e := range p.Evidence {
		for _, bad := range []string{token, random, aws} {
			if strings.Contains(e.Value, bad) || strings.Contains(e.Source, bad) {
				t.Errorf("evidence %q holds a secret-looking value", e.Value)
			}
		}
	}
}

// check that every platform's node label prefixes in the capability map are platform labels here, so a pool doesnt list a label the platform sets
func TestPlatformLabelsCoverCapability(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	// going through each platform's node label prefixes, checking a key under each is the platform's
	for _, pl := range m.Platforms {
		for _, pre := range pl.Markers.NodeLabelPrefixes {
			if !platformLabel(pre + "x") {
				t.Errorf("%s: node label prefix %s isnt a platform label", pl.Name, pre)
			}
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
