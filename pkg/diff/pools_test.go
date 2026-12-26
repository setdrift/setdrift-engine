// tests how two profiles' node pools are compared, on one cloud by name with taints and pod ranges, across clouds by taints only

package diff

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// pools builds a profile on the given cloud holding the given pools
func pools(provider string, ps ...*snapshotv1alpha1.ProfileNodePool) *snapshotv1alpha1.Profile {
	return &snapshotv1alpha1.Profile{Cloud: &snapshotv1alpha1.ProfileCloud{Provider: provider}, NodePools: ps}
}

// pool builds a node pool with the given pod ranges and taints
func pool(name string, cidrs []string, taints ...string) *snapshotv1alpha1.ProfileNodePool {
	return &snapshotv1alpha1.ProfileNodePool{Name: name, PodCidrs: cidrs, Taints: taints}
}

// check that one cluster over time lists the pools added and removed, and each kept pool's taints and pod ranges when they change
func TestComparePoolsOverTime(t *testing.T) {
	before := pools("gcp",
		pool("default", []string{"10.4.0.0/16"}),
		pool("gpu", []string{"10.8.0.0/20"}, "nvidia.com/gpu=present:NoSchedule"),
		pool("batch", []string{"10.4.0.0/16"}))
	after := pools("gcp",
		pool("default", []string{"10.4.0.0/16"}),
		pool("gpu", []string{"10.12.0.0/20"}, "dedicated=ml:NoSchedule", "nvidia.com/gpu=present:NoSchedule"),
		pool("spot", []string{"10.4.0.0/16"}, "cloud.google.com/gke-spot=true:NoSchedule"))
	want := []NodeChange{
		{What: "node pools", A: "batch, default, gpu", B: "default, gpu, spot"},
		{What: "node pool gpu taints", A: "nvidia.com/gpu=present:NoSchedule", B: "dedicated=ml:NoSchedule, nvidia.com/gpu=present:NoSchedule"},
		{What: "node pool gpu pod ranges", A: "10.8.0.0/20", B: "10.12.0.0/20"},
	}
	// checking if the pools added and removed and the gpu pool's changes are listed
	if got := comparePools(before, after, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// checking if the same pools twice list nothing
	if got := comparePools(before, before, nil); got != nil {
		t.Errorf("the same pools: got %+v, want nothing", got)
	}
}

// check that a pool losing its last taint shows a dash, and a renamed pool on one cloud is a pool removed and one added, not a pair
func TestComparePoolsOneCloud(t *testing.T) {
	a := pools("aws", pool("general", nil), pool("gpu", nil, "nvidia.com/gpu:NoSchedule"))
	b := pools("aws", pool("workers", nil), pool("gpu", nil))
	want := []NodeChange{
		{What: "node pools", A: "general, gpu", B: "gpu, workers"},
		{What: "node pool gpu taints", A: "nvidia.com/gpu:NoSchedule", B: "-"},
	}
	// checking if the rename is listed as a change of names and the taint removed shows a dash
	if got := comparePools(a, b, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// check that across clouds pod ranges arent compared, pools named differently pair by identical taints and say so, and the rest are listed by name
func TestComparePoolsAcrossClouds(t *testing.T) {
	eks := pools("aws",
		pool("general", []string{"10.0.0.0/16"}),
		pool("gpu", []string{"10.0.0.0/16"}, "nvidia.com/gpu:NoSchedule"),
		pool("system", []string{"10.0.0.0/16"}, "CriticalAddonsOnly=true:NoSchedule"),
		pool("batch", []string{"10.0.0.0/16"}, "workload=batch:NoSchedule"))
	aks := pools("azure",
		pool("agentpool", []string{"10.244.0.0/16"}, "CriticalAddonsOnly=true:NoSchedule"),
		pool("gpu", []string{"10.244.0.0/16"}, "nvidia.com/gpu:NoSchedule", "sku=gpu:NoSchedule"),
		pool("user", []string{"10.244.0.0/16"}),
		pool("spot", []string{"10.244.0.0/16"}, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule"))
	want := []NodeChange{
		{What: "node pools", A: "batch, gpu", B: "gpu, spot"},
		{What: "node pool paired by taints", A: "general", B: "user"},
		{What: "node pool paired by taints", A: "system", B: "agentpool"},
		{What: "node pool gpu taints", A: "nvidia.com/gpu:NoSchedule", B: "nvidia.com/gpu:NoSchedule, sku=gpu:NoSchedule"},
	}
	// checking if the pairs are named, the unpaired pools listed, and only taints compared
	if got := comparePools(eks, aks, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// checking if pools that all pair by taints list only the pairs
	a := pools("aws", pool("general", []string{"10.0.0.0/16"}))
	b := pools("gcp", pool("default-pool", []string{"10.4.0.0/14"}))
	want = []NodeChange{{What: "node pool paired by taints", A: "general", B: "default-pool"}}
	if got := comparePools(a, b, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("all paired: got %+v\nwant %+v", got, want)
	}
}

// check that across clouds spot and GPU pools tainted each cloud's way pair and show as equal, and the same taints on one cloud stay as they are
func TestComparePoolsEquivalentTaints(t *testing.T) {
	m := featureMap(t)
	gke := pools("gcp",
		pool("default-pool", nil),
		pool("spot", nil, "cloud.google.com/gke-spot=true:NoSchedule"),
		pool("gpu", nil, "nvidia.com/gpu=present:NoSchedule"))
	aks := pools("azure",
		pool("nodepool1", nil),
		pool("spotpool", nil, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule"),
		pool("gpu", nil, "sku=gpu:NoSchedule"))
	want := []NodeChange{{What: "node pool paired by taints", A: "spot", B: "spotpool"}, {What: "node pool paired by taints", A: "default-pool", B: "nodepool1"}}
	// checking if the spot pools pair, the gpu pools taints compare equal and nothing else is listed
	if got := comparePools(gke, aks, m.TaintMeaning); !reflect.DeepEqual(got, sortedPairs(want)) {
		t.Errorf("got %+v\nwant %+v", got, sortedPairs(want))
	}
	// checking if EKS's GPU taint matches GKE's on a pool paired by taints
	eks := pools("aws", pool("accel", nil, "nvidia.com/gpu:NoSchedule"))
	g := pools("gcp", pool("gpu", nil, "nvidia.com/gpu=present:NoSchedule"))
	if got := comparePools(eks, g, m.TaintMeaning); !reflect.DeepEqual(got, []NodeChange{{What: "node pool paired by taints", A: "accel", B: "gpu"}}) {
		t.Errorf("EKS and GKE GPU pools: got %+v", got)
	}
	// checking if a GPU taint and a spot taint dont match each other, the pools differing as spot and in their other taints
	a := pools("aws", onDemand(pool("gpu", nil, "nvidia.com/gpu:NoSchedule")))
	b := pools("azure", pool("gpu", nil, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule"))
	want = []NodeChange{
		{What: "node pool gpu spot", A: "no", B: "yes"},
		{What: "node pool gpu taints", A: "nvidia.com/gpu:NoSchedule", B: "kubernetes.azure.com/scalesetpriority=spot:NoSchedule"},
	}
	if got := comparePools(a, b, m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("GPU against spot: got %+v\nwant %+v", got, want)
	}
	// checking if one GPU taint against two still differs, a Pod tolerating one wouldnt schedule on the other
	b = pools("azure", pool("gpu", nil, "nvidia.com/gpu:NoSchedule", "sku=gpu:NoSchedule"))
	if got := comparePools(a, b, m.TaintMeaning); len(got) != 1 {
		t.Errorf("one GPU taint against two: got %+v, want the taints listed", got)
	}
	// checking if on one cloud two GPU taints that differ are listed
	x := pools("gcp", pool("gpu", nil, "nvidia.com/gpu=present:NoSchedule"))
	y := pools("gcp", pool("gpu", nil, "nvidia.com/gpu:NoSchedule"))
	if got := comparePools(x, y, m.TaintMeaning); len(got) != 1 {
		t.Errorf("one cloud: got %+v, want the taints listed", got)
	}
}

// check that across clouds a pool spot by its label alone, as on EKS, pairs with one spot by its taint and shows as equal, and on one cloud the label changes nothing
func TestComparePoolsSpotLabel(t *testing.T) {
	m := featureMap(t)
	eks := pools("aws", pool("general", nil), spot(pool("batch-spot", nil)))
	aks := pools("azure", pool("nodepool1", nil), spot(pool("spotpool", nil, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule")))
	want := sortedPairs([]NodeChange{{What: "node pool paired by spot label", A: "batch-spot", B: "spotpool"}, {What: "node pool paired by taints", A: "general", B: "nodepool1"}})
	// checking if the spot pools pair with each other and the on-demand ones with each other
	if got := comparePools(eks, aks, m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	// checking if a GKE Spot pool made by hand, labeled and not tainted, pairs with EKS's too
	gke := pools("gcp", pool("default-pool", nil), spot(pool("spot", nil)))
	want = sortedPairs([]NodeChange{{What: "node pool paired by spot label", A: "batch-spot", B: "spot"}, {What: "node pool paired by taints", A: "general", B: "default-pool"}})
	if got := comparePools(eks, gke, m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("EKS and GKE: got %+v\nwant %+v", got, want)
	}
	// checking if a pool by one name is spot by label on one side and by taint on the other, nothing is listed
	a := pools("aws", spot(pool("batch", nil)))
	b := pools("azure", pool("batch", nil, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule"))
	if got := comparePools(a, b, m.TaintMeaning); got != nil {
		t.Errorf("spot both ways: got %+v, want nothing", got)
	}
	// checking if a spot pool and an on-demand one by one name show the spot row only, theyre both untainted
	b = pools("gcp", onDemand(pool("batch", nil)))
	want = []NodeChange{{What: "node pool batch spot", A: "yes", B: "no"}}
	if got := comparePools(a, b, m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("spot against on-demand: got %+v\nwant %+v", got, want)
	}
	// checking if a spot pool by label doesnt pair with an untainted on-demand pool on the other cloud
	a = pools("aws", spot(pool("batch-spot", nil)))
	b = pools("azure", pool("user", nil))
	want = []NodeChange{{What: "node pools", A: "batch-spot", B: "user"}}
	if got := comparePools(a, b, m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("spot against on-demand pair: got %+v\nwant %+v", got, want)
	}
	// checking if a GKE preemptible pool, spot by its own label, matches an EKS spot pool by one name
	a = pools("aws", spot(pool("batch", nil)))
	b = pools("gcp", spot(pool("batch", nil)))
	if got := comparePools(a, b, m.TaintMeaning); got != nil {
		t.Errorf("EKS spot and GKE preemptible: got %+v, want nothing", got)
	}
	// checking if a GKE preemptible pool tainted as Google suggests counts as spot by the taint, with no label recorded
	b = pools("gcp", pool("batch", nil, "cloud.google.com/gke-preemptible=true:NoSchedule"))
	if got := comparePools(a, b, m.TaintMeaning); got != nil {
		t.Errorf("EKS spot and tainted GKE preemptible: got %+v, want nothing", got)
	}
}

// check that with no capability map the built-in one is loaded, so a pool spot by its label and tainted spot pairs with the other clouds spot pools
func TestComparePoolsSpotNoMap(t *testing.T) {
	aks := pools("azure", pool("nodepool1", nil), spot(pool("spotpool", nil, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule")))
	gke := pools("gcp", pool("default-pool", nil), spot(pool("shop-spot", nil, "cloud.google.com/gke-spot=true:NoSchedule")))
	eks := pools("aws", pool("general", nil), spot(pool("batch-spot", nil)))
	want := append([]NodeChange{{What: "cloud", A: "azure", B: "gcp"}}, sortedPairs([]NodeChange{{What: "node pool paired by taints", A: "spotpool", B: "shop-spot"}, {What: "node pool paired by taints", A: "nodepool1", B: "default-pool"}})...)
	// checking if the AKS and GKE spot pools pair by their spot taints
	if got := compareProfiles(nil, aks, gke, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("AKS and GKE: got %+v\nwant %+v", got, want)
	}
	// checking if the EKS spot pool, spot by its label alone, pairs with the tainted AKS one
	want = append([]NodeChange{{What: "cloud", A: "aws", B: "azure"}}, sortedPairs([]NodeChange{{What: "node pool paired by spot label", A: "batch-spot", B: "spotpool"}, {What: "node pool paired by taints", A: "general", B: "nodepool1"}})...)
	if got := compareProfiles(nil, eks, aks, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("EKS and AKS: got %+v\nwant %+v", got, want)
	}
	// checking if a pool by one name, spot on both and tainted on one, shows only the cloud
	a := pools("aws", spot(pool("batch", nil)))
	b := pools("gcp", spot(pool("batch", nil, "cloud.google.com/gke-spot=true:NoSchedule")))
	cloud := NodeChange{What: "cloud", A: "aws", B: "gcp"}
	if got := compareProfiles(nil, a, b, nil); !reflect.DeepEqual(got, []NodeChange{cloud}) {
		t.Errorf("one name: got %+v, want the cloud only", got)
	}
	// checking if a taint on a label no platform taints, like Karpenter's capacity type, still shows against GKE's spot taint
	a = pools("aws", spot(pool("batch", nil, "karpenter.sh/capacity-type=spot:NoSchedule")))
	want = []NodeChange{cloud, {What: "node pool batch taints", A: "karpenter.sh/capacity-type=spot:NoSchedule", B: "cloud.google.com/gke-spot=true:NoSchedule"}}
	if got := compareProfiles(nil, a, b, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("Karpenter taint: got %+v\nwant %+v", got, want)
	}
}

// spot marks a test pool as recorded spot
func spot(p *snapshotv1alpha1.ProfileNodePool) *snapshotv1alpha1.ProfileNodePool {
	p.Spot = proto.Bool(true)
	return p
}

// onDemand marks a test pool as recorded not spot
func onDemand(p *snapshotv1alpha1.ProfileNodePool) *snapshotv1alpha1.ProfileNodePool {
	p.Spot = proto.Bool(false)
	return p
}

// check that on one cloud a pool moved between spot and on-demand shows a spot row, as an EKS node group made SPOT then ON_DEMAND does
func TestComparePoolsSpotOverTime(t *testing.T) {
	m := featureMap(t)
	before := pools("aws", spot(pool("batch", nil)))
	after := pools("aws", onDemand(pool("batch", nil)))
	want := []NodeChange{{What: "node pool batch spot", A: "yes", B: "no"}}
	// checking if the change shows, with or without a capability map
	if got := comparePools(before, after, m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if got := comparePools(before, after, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("no map: got %+v\nwant %+v", got, want)
	}
	// checking if the same pool twice lists nothing
	if got := comparePools(before, before, m.TaintMeaning); got != nil {
		t.Errorf("the same pool: got %+v, want nothing", got)
	}
}

// check that on one cloud a pool whose spot varies, like a Karpenter NodePool allowing spot and on-demand, shows no spot row when its nodes change kind, and across clouds still does
func TestComparePoolsSpotVaries(t *testing.T) {
	m := featureMap(t)
	varies := func(p *snapshotv1alpha1.ProfileNodePool) *snapshotv1alpha1.ProfileNodePool {
		p.SpotVaries = true
		return p
	}
	before := pools("aws", varies(spot(pool("general", nil))))
	after := pools("aws", varies(onDemand(pool("general", nil))))
	// checking if the Karpenter pool going from all spot to mixed lists nothing, either way, or with only one side varying
	for _, c := range [][2]*snapshotv1alpha1.Profile{{before, after}, {after, before}, {pools("aws", spot(pool("general", nil))), after}} {
		if got := comparePools(c[0], c[1], m.TaintMeaning); got != nil {
			t.Errorf("one cloud: got %+v, want nothing", got)
		}
	}
	// checking if across clouds the spot row still shows
	want := []NodeChange{{What: "node pool general spot", A: "yes", B: "no"}}
	if got := comparePools(before, pools("azure", onDemand(pool("general", nil))), m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("across clouds: got %+v\nwant %+v", got, want)
	}
}

// check that a snapshot from before spot labels were read, its pools spot unset, shows no spot row against one that records it
func TestComparePoolsSpotUnrecorded(t *testing.T) {
	m := featureMap(t)
	old := pools("aws", pool("batch", nil))
	// checking if an old snapshot against a spot or an on-demand pool shows nothing, either way
	for _, p := range []*snapshotv1alpha1.ProfileNodePool{spot(pool("batch", nil)), onDemand(pool("batch", nil))} {
		if got := comparePools(old, pools("aws", p), m.TaintMeaning); got != nil {
			t.Errorf("old against spot %v: got %+v, want nothing", p.GetSpot(), got)
		}
		if got := comparePools(pools("aws", p), old, m.TaintMeaning); got != nil {
			t.Errorf("spot %v against old: got %+v, want nothing", p.GetSpot(), got)
		}
	}
	// checking if an old snapshot's pool tainted spot is still spot, so it shows against one recorded on-demand
	tainted := pools("azure", pool("batch", nil, "kubernetes.azure.com/scalesetpriority=spot:NoSchedule"))
	want := []NodeChange{
		{What: "node pool batch spot", A: "yes", B: "no"},
		{What: "node pool batch taints", A: "kubernetes.azure.com/scalesetpriority=spot:NoSchedule", B: "-"},
	}
	if got := comparePools(tainted, pools("azure", onDemand(pool("batch", nil))), m.TaintMeaning); !reflect.DeepEqual(got, want) {
		t.Errorf("old tainted against on-demand: got %+v\nwant %+v", got, want)
	}
}

// sortedPairs orders pair rows by side A's pool, as pairByTaints does
func sortedPairs(c []NodeChange) []NodeChange {
	slices.SortFunc(c, func(x, y NodeChange) int { return strings.Compare(x.A, y.A) })
	return c
}

// check that taints held by more than one unmatched pool on a side dont pair by guess
func TestComparePoolsAmbiguousTaints(t *testing.T) {
	a := pools("aws", pool("general", nil), pool("web", nil))
	b := pools("azure", pool("user", nil), pool("api", nil))
	want := []NodeChange{{What: "node pools", A: "general, web", B: "api, user"}}
	// checking if neither side's untainted pools are paired
	if got := comparePools(a, b, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

// check that a snapshot from before node pools were read lists nothing about them, either way round
func TestComparePoolsOldSnapshot(t *testing.T) {
	old := pools("aws")
	current := pools("aws", pool("general", nil))
	// checking if an old snapshot against a current one lists nothing
	if got := comparePools(old, current, nil); got != nil {
		t.Errorf("old then current: got %+v, want nothing", got)
	}
	if got := comparePools(current, old, nil); got != nil {
		t.Errorf("current then old: got %+v, want nothing", got)
	}
}

// check that node pools show in the profile of a comparison across clouds and dont count as differences
func TestPoolsAcrossCloudsNotCounted(t *testing.T) {
	a, b := cloudSnap("eks", "aws", "", "us-east-2"), cloudSnap("aks", "azure", "", "eastus")
	a.Inventory.Profile.NodePools = []*snapshotv1alpha1.ProfileNodePool{pool("general", nil), pool("gpu", nil, "nvidia.com/gpu:NoSchedule")}
	b.Inventory.Profile.NodePools = []*snapshotv1alpha1.ProfileNodePool{pool("user", nil)}
	r := mustCompare(t, a, b, Options{})
	var what []string
	// collecting the properties the profile lists
	for _, p := range r.Profile {
		what = append(what, p.What)
	}
	// checking if the pools are in the profile and the comparison still matches
	if !reflect.DeepEqual(what, []string{"cloud", "region", "node pools", "node pool paired by taints"}) || !r.Same() {
		t.Errorf("got profile %v, same %v, want the pools shown and not counted", what, r.Same())
	}
}

// check that a pool's labels are compared on one cloud and across clouds when both snapshots read them, and not against a snapshot from before labels were read
func TestComparePoolLabels(t *testing.T) {
	labeled := func(name string, read bool, labels ...string) *snapshotv1alpha1.ProfileNodePool {
		return &snapshotv1alpha1.ProfileNodePool{Name: name, Labels: labels, LabelsRead: read}
	}
	gke := pools("gcp", labeled("gpu", true, "workload=gpu"), labeled("web", true, "shop.acme.io/team=web"))
	// the same cluster later, the gpu pool relabeled and the web pool's label removed
	later := pools("gcp", labeled("gpu", true, "workload=ml"), labeled("web", true))
	want := []NodeChange{
		{What: "node pool gpu labels", A: "workload=gpu", B: "workload=ml"},
		{What: "node pool web labels", A: "shop.acme.io/team=web", B: "-"},
	}
	// checking if the changed and removed labels are listed
	if got := comparePools(gke, later, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("one cloud: got %+v\nwant %+v", got, want)
	}
	// an AKS cluster with the same pools, one missing the gpu label
	aks := pools("azure", labeled("gpu", true), labeled("web", true, "shop.acme.io/team=web"))
	want = []NodeChange{{What: "node pool gpu labels", A: "workload=gpu", B: "-"}}
	// checking if across clouds the labels people set are compared too
	if got := comparePools(gke, aks, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("across clouds: got %+v\nwant %+v", got, want)
	}
	// an older snapshot of the cluster, its pools without labels read
	old := pools("gcp", labeled("gpu", false), labeled("web", false))
	// checking if pools without labels read arent compared by labels
	if got := comparePools(old, gke, nil); got != nil {
		t.Errorf("older snapshot: got %+v, want nothing", got)
	}
	// checking if the older snapshot on side B isnt compared by labels either
	if got := comparePools(gke, old, nil); got != nil {
		t.Errorf("older snapshot on side B: got %+v, want nothing", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
