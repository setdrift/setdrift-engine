// reads the node pools from the nodes, the taints and labels each pool's nodes carry, whether theyre spot and the pod ranges they take

package profile

import (
	"net/netip"
	"slices"
	"strings"

	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/redact"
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

// platformLabelDomains are the label domains Kubernetes, the clouds and the node provisioners set on nodes, a key whose domain is one of these or under one is the platform's, not the pool's own
// they cover every platform's node label prefixes in the capability map, kept in step by a test
var platformLabelDomains = []string{
	// Kubernetes' own, hostname, zone, region, instance type, OS and the like, and node feature discovery's under feature.node.kubernetes.io
	// https://kubernetes.io/docs/reference/labels-annotations-taints/
	"kubernetes.io",
	"k8s.io",
	// GKE's, like cloud.google.com/gke-nodepool and machine-family, and the gke.io ones seen on GKE nodes, addon.gke.io, disk-type.gke.io, iam.gke.io, topology.gke.io
	"cloud.google.com",
	"gke.io",
	// EKS's, eks.amazonaws.com/nodegroup and capacityType, the AWS CSI drivers' topology.ebs.csi.aws.com, and topology.k8s.aws/zone-id
	"amazonaws.com",
	"aws.com",
	"k8s.aws",
	// eksctl's, alpha.eksctl.io/cluster-name and nodegroup-name
	"eksctl.io",
	// AKS's reserved prefix, https://learn.microsoft.com/azure/aks/use-labels#reserved-prefixes
	"kubernetes.azure.com",
	// Karpenter's, and the cloud ones under it, karpenter.k8s.aws and karpenter.azure.com
	"karpenter.sh",
	"karpenter.azure.com",
	// the Azure disk and file CSI drivers', topology.disk.csi.azure.com/zone on AKS nodes
	"csi.azure.com",
	// NVIDIA's GPU feature discovery and GPU operator's, nvidia.com/gpu.product, gpu.count and the like, and the gfd.timestamp it stamps
	"nvidia.com",
	// AMD's GPU device plugin labeller and GPU operator's, amd.com/gpu.family and the like
	"amd.com",
}

// platformBareLabels are the labels with no domain a platform sets on every node, AKS's deprecated ones still set beside their kubernetes.azure.com names
// https://learn.microsoft.com/azure/aks/use-labels#deprecated-labels
var platformBareLabels = []string{"agentpool", "storageprofile", "storagetier", "accelerator"}

// platformLabel tells if a node label's key is one Kubernetes or the platform sets, by its domain or as one of the bare ones
func platformLabel(key string) bool {
	domain, _, ok := strings.Cut(key, "/")
	// checking if the key has no domain, if so its the platform's only when its one of the bare ones
	if !ok {
		return slices.Contains(platformBareLabels, key)
	}
	// going through the platform domains, checking if the key's is one or under one
	for _, d := range platformLabelDomains {
		if domain == d || strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return false
}

// nodeLabels takes a node and gives back its labels as key=value, the platform's own left out
func nodeLabels(n unstructured.Unstructured) []string {
	var out []string
	// going through the node's labels
	for k, v := range n.GetLabels() {
		// checking if its a label the platform sets, if so its left out
		if platformLabel(k) {
			continue
		}
		// checking if the label or its key looks like a secret, if so its left out
		if redact.HasCredential(k+"="+v) || redact.Label(k) != k {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}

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
		// checking if the taint or its key looks like a secret, if so its left out
		if redact.HasCredential(s) || redact.Label(key) != key {
			continue
		}
		out = append(out, s+":"+stringOf(t, "effect"))
	}
	return out
}

// nodePools takes the nodes and lists their pools, each with the taints and labels all of its nodes carry, whether all are spot and the range holding their pod ranges
// a node with no pool label isnt in any pool and is left out
func (b *builder) nodePools(nodes []unstructured.Unstructured) {
	type pool struct {
		taints []string
		labels []string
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
		taints, labels := nodeTaints(n), nodeLabels(n)
		p, ok := pools[name]
		// checking if its the pool's first node, if so its taints, labels and whether its spot start the pool's, else only what every node has is kept
		spot := spotNode(n.GetLabels())
		if !ok {
			p = &pool{taints: taints, labels: labels, spot: spot}
			pools[name] = p
			names = append(names, name)
		} else {
			p.taints = slices.DeleteFunc(p.taints, func(t string) bool { return !slices.Contains(taints, t) })
			p.labels = slices.DeleteFunc(p.labels, func(l string) bool { return !slices.Contains(labels, l) })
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
		slices.Sort(p.labels)
		np := &snapshotv1alpha1.ProfileNodePool{Name: name, Taints: p.taints, Labels: p.labels, LabelsRead: true, Spot: proto.Bool(p.spot), SpotVaries: p.varies}
		// checking if the pool's nodes are all spot, if so its listed for the evidence
		if p.spot {
			b.found("node pool "+name+" spot", nodesSource+" (metadata.labels)")
		}
		// going through the pool's taints for the evidence
		for _, t := range p.taints {
			b.found("node pool "+name+" taint "+t, nodesSource+" (spec.taints)")
		}
		// going through the pool's labels for the evidence
		for _, l := range p.labels {
			b.found("node pool "+name+" label "+l, nodesSource+" (metadata.labels)")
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
