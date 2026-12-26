// Package ownership keeps the objects that carry configuration, like a Deployment, and drops the ones generated from them, like its ReplicaSets and Pods, or by the cluster itself, which a new cluster creates again
package ownership

import (
	"context"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ControllerOwnerResolver is the ownership stage, for resource.Stage
// it drops objects whose controller owner is collected, and keeps and flags those whose owner is missing
type ControllerOwnerResolver struct{}

// Name gives back the stage's name, for resource.Stage
func (ControllerOwnerResolver) Name() string { return "ownership" }

// Process takes the collected objects and gives back the ones that carry configuration, with findings counting what was dropped and why, for resource.Stage
func (ControllerOwnerResolver) Process(_ context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	present := make(map[types.UID]bool, len(objs))
	// going over the objects to note each uid that is present
	for _, o := range objs {
		// checking if the object has a uid, manifests read from a directory usually have none
		if uid := o.GetUID(); uid != "" {
			present[uid] = true
		}
	}

	out := make([]*resource.Object, 0, len(objs))
	// how many objects were dropped as garbage per namespace, and as generated per reason
	garbage := map[string]int{}
	generated := map[string]int{}
	// invoking newIndex to gather what the generated rules need about the other objects, its defined in generated.go
	idx := newIndex(objs)
	// going over each object to decide by its controller owner if its kept
	for _, o := range objs {
		// invoking metav1.GetControllerOfNoCopy for the object's controller owner, its defined in k8s.io/apimachinery
		owner := metav1.GetControllerOfNoCopy(o)
		// checking if the object has no owner or one that isnt collected, only those are matched against the generated rules
		// children of a collected object are dropped below without a count
		if owner == nil || !present[owner.UID] {
			// invoking generatedBy and checking if the cluster generates this object, if so its counted and dropped, its defined in generated.go
			if by := generatedBy(o, idx); by != "" {
				generated[by]++
				continue
			}
		}
		// invoking crossplaneDependency and checking if Crossplane installed it as another package's dependency, if so its marked for provenance, its defined in generated.go
		// the Lock is dropped above, so only this stage can tell
		if crossplaneDependency(o, idx) {
			o.InstalledBy = CrossplaneDependency
		}
		// checking what we know about the owner, the first case that matches wins
		switch {
		// no owner, the object is kept
		case owner == nil:
			// invoking DefaultActivationPolicy and checking if its Crossplane's default ManagedResourceActivationPolicy, if so its kept with a warning, its defined below
			// an MRD can't go back to Inactive, so applying it on a cluster installed with fewer activations turns on MRDs for good
			if DefaultActivationPolicy(o.GroupVersionKind().Group, o.GetKind(), o.GetName()) {
				// invoking AddFinding to attach the warning, its defined in pkg/resource/resource.go
				o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "DEFAULT_ACTIVATION_POLICY",
					"applying the default ManagedResourceActivationPolicy activates every ManagedResourceDefinition its spec.activate matches, which can't be undone, so check spec.activate against the target cluster's provider.defaultActivations Helm value first, or leave it out")
			}
			out = append(out, o)
		// the owner is in the collection, so this child isnt kept, the parent carries the config
		case present[owner.UID]:
		// the owner is gone, so the garbage collector is deleting this object
		// exported, a GitOps tool would recreate it
		case o.OwnerStatus == resource.OwnerDeleted:
			garbage[o.GetNamespace()]++
		// invoking IsChild to tell if its generated from an object of a type that is never collected, like a mirror Pod from a Node, its defined below
		case IsChild(o, present):
		// the owner's type wasnt collected, the object is kept with a warning saying why
		case o.OwnerStatus == resource.OwnerNotCollected:
			// invoking AddFinding to attach the warning, its defined in pkg/resource/resource.go
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "OWNER_NOT_EXPORTED",
				"controller owner %s %s was not collected (its type was skipped, outside the requested namespaces, or not readable); kept as a top-level object",
				owner.Kind, owner.Name)
			out = append(out, o)
		// the owner is missing for a reason we dont know, the object is kept with a warning
		default:
			// invoking AddFinding to attach the warning, its defined in pkg/resource/resource.go
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_WARNING, "OWNER_NOT_EXPORTED",
				"controller owner %s %s is not in the export; kept as a top-level object", owner.Kind, owner.Name)
			out = append(out, o)
		}
	}

	var findings []*snapshotv1alpha1.Finding
	reasons := make([]string, 0, len(generated))
	// collecting the reasons so the findings come out in a stable order
	for by := range generated {
		reasons = append(reasons, by)
	}
	sort.Strings(reasons)
	// going over each reason and building its finding
	for _, by := range reasons {
		// invoking resource.NewFinding to build it, its defined in pkg/resource/resource.go, and text.Plural and text.Word for the wording, theyre defined in internal/text/text.go
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "GENERATED_SKIPPED",
			"%s generated by %s %s not exported", text.Plural(generated[by], "object", "objects"), by, text.Word(generated[by], "was", "were"))
		// the count as a field, so a reader doesnt parse the message
		f.Count = int32(generated[by])
		findings = append(findings, f)
	}
	namespaces := make([]string, 0, len(garbage))
	// collecting the namespaces with garbage so the findings come out in a stable order
	for ns := range garbage {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)
	// going over each namespace and building its finding
	for _, ns := range namespaces {
		// invoking resource.NewFinding to build it, its defined in pkg/resource/resource.go, and text.Plural and text.Word for the wording, theyre defined in internal/text/text.go
		f := resource.NewFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "OWNER_DELETED_SKIPPED",
			"%s in namespace %q %s not exported: their controller owner was deleted, so the garbage collector is deleting them",
			text.Plural(garbage[ns], "object", "objects"), ns, text.Word(garbage[ns], "was", "were"))
		// the namespace and the count as fields, so a reader doesnt parse the message
		f.Namespace, f.Count = ns, int32(garbage[ns])
		findings = append(findings, f)
	}
	return out, findings, nil
}

// DefaultActivationPolicy takes an object's API group, kind and name and tells if its Crossplane's default ManagedResourceActivationPolicy, the one its init creates from the chart's provider.defaultActivations
// RESTORE.md uses it too, so the warning and the restore line always agree
func DefaultActivationPolicy(group, kind, name string) bool {
	return group == "apiextensions.crossplane.io" && kind == "ManagedResourceActivationPolicy" && name == "default"
}

// CrossplaneDependency is the InstalledBy of a package Crossplane installed as another package's dependency
const CrossplaneDependency = "Crossplane (as another package's dependency)"

// mirrorPodAnnotation marks the API copy of a static Pod, which the kubelet creates from a file on its node, the Node is its controller owner
const mirrorPodAnnotation = "kubernetes.io/config.mirror"

// IsChild takes an object and the uids collected and tells if o is generated from another object and so isnt exported, its controller owner is in present, was deleted, or is a Node, for mirror Pods since Nodes are never collected
// collect.ClusterCollector uses it to decide which metadata-only objects to leave unfetched, so the two always agree, if they didnt a metadata-only object would reach snapshot.Build
func IsChild(o *resource.Object, present map[types.UID]bool) bool {
	owner := metav1.GetControllerOfNoCopy(o)
	// checking if theres no controller owner, if so its not a child
	if owner == nil {
		return false
	}
	// checking if the owner was collected or was deleted
	if present[owner.UID] || o.OwnerStatus == resource.OwnerDeleted {
		return true
	}
	// checking if its a mirror Pod, a static Pod's API copy, whose owner is its Node
	gvk := o.GroupVersionKind()
	_, mirror := o.GetAnnotations()[mirrorPodAnnotation]
	return mirror && gvk.Group == "" && gvk.Kind == "Pod" && owner.Kind == "Node"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
