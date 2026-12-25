// removes what Karpenter writes back onto the NodePools and node classes people define, so an export keeps only their spec and a diff doesnt count Karpenter's writes
// the objects Karpenter creates itself, its NodeClaims, the Nodes it launches and its leader election Lease, are runtime state the collector leaves out, see runtimeState in pkg/collect/cluster.go
// names from Karpenter v1.16.0 (kubernetes-sigs/karpenter and aws/karpenter-provider-aws) and karpenter-provider-azure v1.15.2

package normalize

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/structured-merge-diff/v7/fieldpath"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// Karpenter writes with two field managers, both in defaultControllerManagers in managedfields.go and kept in step with karpenterManagers in pkg/provenance/owner.go
// karpenter is its controller's, the core operator sets the client's user agent to karpenter/<version> (AppName in pkg/operator/operator.go) and the API server names the manager after it, seen on kind with the kwok provider
// karpenter-aks is the Azure provider's own clients (GetUserAgentExtension in pkg/auth/util.go), AKS node auto-provisioning runs it
// its leader election writes as controller, the binary's name, too common a name to trust, and Leases arent exported anyway

// the GroupKind of each kind Karpenter writes its hash on, the rules table in normalize.go is keyed by them
var (
	nodePoolGK     = schema.GroupKind{Group: "karpenter.sh", Kind: "NodePool"}
	ec2NodeClassGK = schema.GroupKind{Group: "karpenter.k8s.aws", Kind: "EC2NodeClass"}
	aksNodeClassGK = schema.GroupKind{Group: "karpenter.azure.com", Kind: "AKSNodeClass"}
)

// karpenterHashes are the annotations Karpenter's hash controllers write on each kind, a hash of the spec and the version of the hash, which it compares with its NodeClaims' to find drifted nodes
// NodePoolHashAnnotationKey in pkg/apis/v1/labels.go (core), AnnotationEC2NodeClassHash in pkg/apis/v1/labels.go (AWS), AnnotationAKSNodeClassHash in pkg/apis/v1beta1/labels.go (Azure)
// Karpenter documents each as set by itself and internal, a new cluster's Karpenter writes them again from the spec
var karpenterHashes = map[schema.GroupKind][]string{
	nodePoolGK:     {"karpenter.sh/nodepool-hash", "karpenter.sh/nodepool-hash-version"},
	ec2NodeClassGK: {"karpenter.k8s.aws/ec2nodeclass-hash", "karpenter.k8s.aws/ec2nodeclass-hash-version"},
	aksNodeClassGK: {"karpenter.azure.com/aksnodeclass-hash", "karpenter.azure.com/aksnodeclass-hash-version"},
}

// hashWriters are the field managers that write Karpenter's hashes but arent in defaultControllerManagers, as their other fields can matter
// eks-auto-mode is the Karpenter EKS Auto Mode runs, it writes the NodePool hash on the NodePools people define, seen in the kept EKS Auto Mode snapshots
var hashWriters = map[string]bool{"eks-auto-mode": true}

// karpenterHash takes a NodePool or a node class and removes the hash annotations Karpenter wrote on it
// pruneControllerFields already removed them when managedFields name Karpenter as their only writer, this covers an export from files without managedFields and EKS Auto Mode's Karpenter
// an annotation another field manager owns was sent on purpose and stays, invoking ownedOnlyBy which is defined below
func karpenterHash(o *resource.Object) {
	// going through the kind's hash annotations
	for _, key := range karpenterHashes[o.GroupVersionKind().GroupKind()] {
		// checking if no field manager but Karpenter's owns it, if so Karpenter wrote it, invoking dropAnnotation which is defined in defaults.go
		if ownedOnlyBy(o, hashWriters, "metadata", "annotations", key) {
			dropAnnotation(o, key)
		}
	}
}

// ownedOnlyBy tells if no managedFields entry but those of the given managers owns the field at path or anything under it, true when the object has no managedFields
func ownedOnlyBy(o *resource.Object, managers map[string]bool, path ...string) bool {
	parts := make([]any, len(path))
	// turning the path into the parts fieldpath.MakePath takes
	for i, p := range path {
		parts[i] = p
	}
	fp, err := fieldpath.MakePath(parts...)
	// checking if the path couldnt be made, if so theres no proof
	if err != nil {
		return false
	}
	// invoking ownedOnlyByPath to check, its defined in injection.go
	return ownedOnlyByPath(o, fp, managers)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
