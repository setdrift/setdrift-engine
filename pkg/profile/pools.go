// reads the node pools from the nodes, the taints each pool's nodes carry, whether theyre spot and the pod ranges they take

package profile

import (
	"net/netip"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/inventory"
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

// spotLabels are the labels each platform puts on a spot node, by key and the value that means spot, kept in step with the capability map's spot labels by a test
// a pool is spot when all its nodes carry one, EKS taints no spot node, so on EKS the label is the only sign
var spotLabels = map[string]string{
	// EKS managed node groups label each node with its capacity type, ON_DEMAND or SPOT, and add no taint
	// https://docs.aws.amazon.com/eks/latest/userguide/managed-node-groups.html#managed-node-group-capacity-types
	"eks.amazonaws.com/capacityType": "SPOT",
	// Karpenter, EKS Auto Mode among its users, labels each node it launches with its capacity type, spot, on-demand or reserved
	// https://docs.aws.amazon.com/eks/latest/userguide/create-node-pool.html, https://karpenter.sh/docs/concepts/scheduling/
	"karpenter.sh/capacity-type": "spot",
	// AKS labels a Spot node pool's nodes with its priority, the deprecated scalesetpriority label still set beside the one AKS now recommends
	// https://learn.microsoft.com/azure/aks/spot-node-pool, https://learn.microsoft.com/azure/aks/use-labels
	"kubernetes.azure.com/scalesetpriority": "spot",
	"kubernetes.azure.com/priority":         "spot",
	// GKE labels Spot VM nodes, whether or not the pool is tainted, https://cloud.google.com/kubernetes-engine/docs/concepts/spot-vms
	"cloud.google.com/gke-spot": "true",
	// GKE labels preemptible VM nodes, the older kind of spot, https://cloud.google.com/kubernetes-engine/docs/how-to/preemptible-vms
	"cloud.google.com/gke-preemptible": "true",
}

// karpenterPool is the label naming a node's Karpenter NodePool, one that can launch spot and on-demand nodes alike, https://karpenter.sh/docs/concepts/nodepools/
const karpenterPool = "karpenter.sh/nodepool"

// spotNode tells if a node's labels carry one of the spot labels with the value that means spot, in any case, as one of Azure's guides writes AKS's as Spot
func spotNode(labels map[string]string) bool {
	// going through the spot labels, checking each against the node's
	for k, v := range spotLabels {
		// checking if the node carries this label with the spot value
		if strings.EqualFold(labels[k], v) {
			return true
		}
	}
	return false
}

// SpotTaint tells if a taint, as key=value:NoSchedule, is on a spot label with its spot value, as AKS and GKE taint their spot nodes
func SpotTaint(t string) bool {
	kv, ok := strings.CutSuffix(t, ":NoSchedule")
	k, v, found := strings.Cut(kv, "=")
	// invoking spotNode to check the key and value as a label, its defined above
	return ok && found && spotNode(map[string]string{k: v})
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

// nodePools takes the nodes and lists their pools, each with the taints all of its nodes carry, whether all are spot and the range holding their pod ranges
// a node with no pool label isnt in any pool and is left out
func (b *builder) nodePools(nodes []unstructured.Unstructured) {
	type pool struct {
		taints []string
		spot   bool
		varies bool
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
		// checking if its the pool's first node, if so its taints and whether its spot start the pool's, else only what every node has is kept
		spot := spotNode(n.GetLabels())
		if !ok {
			p = &pool{taints: taints, spot: spot}
			pools[name] = p
			names = append(names, name)
		} else {
			p.taints = slices.DeleteFunc(p.taints, func(t string) bool { return !slices.Contains(taints, t) })
			// checking if this node and the pool so far differ as spot, if so the pool mixes them and whether its spot varies
			p.varies = p.varies || spot != p.spot
			p.spot = p.spot && spot
		}
		// checking if a Karpenter NodePool names the pool, if so it can launch spot and on-demand nodes and whether its spot varies
		if n.GetLabels()[karpenterPool] == name {
			p.varies = true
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
		np := &snapshotv1alpha1.ProfileNodePool{Name: name, Taints: p.taints, Spot: proto.Bool(p.spot), SpotVaries: p.varies}
		// checking if the pool's nodes are all spot, if so its listed for the evidence
		if p.spot {
			b.found("node pool "+name+" spot", nodesSource+" (metadata.labels)")
		}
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
