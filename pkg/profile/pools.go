// reads the node pools from the nodes, the taints each pool's nodes carry and the pod ranges they take, and the GKE features their API groups show

package profile

import (
	"net/netip"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// lifecycleTaints are the taints Kubernetes and the autoscalers put on a node for a while, a node not ready, cordoned or being taken away, which say nothing about the pool
// a key ending in / is a prefix
var lifecycleTaints = []string{
	"node.kubernetes.io/",
	"node.cloudprovider.kubernetes.io/",
	"ToBeDeletedByClusterAutoscaler",
	"DeletionCandidateOfClusterAutoscaler",
	"karpenter.sh/disrupted",
	"karpenter.sh/disruption",
	"node.cilium.io/agent-not-ready",
}

// lifecycleTaint tells if a taint's key is one the node lifecycle puts on for a while
func lifecycleTaint(key string) bool {
	// going through the lifecycle taints, a prefix or a whole key
	for _, l := range lifecycleTaints {
		// checking if the key is this one or under its prefix
		if key == l || strings.HasSuffix(l, "/") && strings.HasPrefix(key, l) {
			return true
		}
	}
	return false
}

// nodeTaints takes a node and gives back its taints as key=value:Effect, the lifecycle's own left out
func nodeTaints(n unstructured.Unstructured) []string {
	var out []string
	// going through the node's taints
	for _, t := range maps(n.Object, "spec", "taints") {
		key := stringOf(t, "key")
		// checking if its a taint the lifecycle puts on for a while, if so its left out
		if key == "" || lifecycleTaint(key) {
			continue
		}
		s := key
		// checking if the taint has a value, a taint can be its key alone
		if v := stringOf(t, "value"); v != "" {
			s += "=" + v
		}
		out = append(out, s+":"+stringOf(t, "effect"))
	}
	return out
}

// nodePools takes the nodes and lists their pools, each with the taints all of its nodes carry and the range holding their pod ranges
// a node with no pool label isnt in any pool and is left out
func (b *builder) nodePools(nodes []unstructured.Unstructured) {
	type pool struct {
		taints []string
		ranges []netip.Prefix
	}
	pools := map[string]*pool{}
	var names []string
	// going through the nodes, giving each to its pool
	for _, n := range nodes {
		// invoking inventory.PoolOf to name the node's pool, its defined in pkg/inventory/nodes.go
		name := inventory.PoolOf(n.GetLabels())
		// checking if the node is in a pool
		if name == "" {
			continue
		}
		taints := nodeTaints(n)
		p, ok := pools[name]
		// checking if its the pool's first node, if so its taints start the pool's, else only the taints every node has are kept
		if !ok {
			p = &pool{taints: taints}
			pools[name] = p
			names = append(names, name)
		} else {
			p.taints = slices.DeleteFunc(p.taints, func(t string) bool { return !slices.Contains(taints, t) })
		}
		// going through the node's pod ranges
		for _, c := range append(stringList(n.Object, "spec", "podCIDRs"), stringOf(n.Object, "spec", "podCIDR")) {
			// checking if its a range not yet listed for the pool
			if pr, err := netip.ParsePrefix(c); err == nil && !slices.Contains(p.ranges, pr) {
				p.ranges = append(p.ranges, pr)
			}
		}
	}
	slices.Sort(names)
	// going through the pools in the order of their names
	for _, name := range names {
		p := pools[name]
		slices.Sort(p.taints)
		np := &snapshotv1alpha1.ProfileNodePool{Name: name, Taints: p.taints}
		// going through the pool's taints for the evidence
		for _, t := range p.taints {
			b.found("node pool "+name+" taint "+t, nodesSource+" (spec.taints)")
		}
		// invoking covering for each address family, its defined in cidr.go
		for _, c := range covering(p.ranges) {
			np.PodCidrs = append(np.PodCidrs, c.String())
			b.found("node pool "+name+" pod ranges within "+c.String(), nodesSource+" (spec.podCIDR)")
		}
		b.p.NodePools = append(b.p.NodePools, np)
	}
}

// groupFeatures are the API groups whose objects, or the custom resource definitions that define them, show the cluster has a GKE feature, by group
// the definitions show it in an export of the whole cluster, the objects in one of some namespaces, which doesnt read the cluster-scoped definitions
// theyre apart from featureKinds in classes.go, whose rows the capability map's feature table pairs across clouds, gitops and backup have no rows there yet
var groupFeatures = map[string]known{
	// Config Sync installs the configsync.gke.io kinds RootSync and RepoSync
	// https://cloud.google.com/kubernetes-engine/enterprise/config-sync/docs/reference/rootsync-reposync-fields
	"configsync.gke.io": {role: "gitops", name: "config-sync"},
	// Backup for GKE's agent installs the gkebackup.gke.io kinds, ProtectedApplication among them
	// https://cloud.google.com/kubernetes-engine/docs/add-on/backup-for-gke/how-to/protected-application
	"gkebackup.gke.io": {role: "backup", name: "backup-for-gke"},
}

// groupFeature takes an object's group and where it was found and lists the feature its group shows, if any, once under the first object found
// a custom resource definition is taken by the group it defines
func (b *builder) groupFeature(o *resource.Object, group, src string) {
	// checking if its a custom resource definition, if so the group it defines is the one that counts
	if group == "apiextensions.k8s.io" && o.GetKind() == "CustomResourceDefinition" {
		group, _, _ = unstructured.NestedString(o.Object, "spec", "group")
	}
	// checking if its a group that shows a feature
	if k, ok := groupFeatures[group]; ok {
		// invoking addComponent to list it once, its defined in components.go
		b.addComponent(k, "", src)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
