// the platform rule for OpenShift, the objects its cluster version operator applies from the release

package provenance

import (
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the annotations of the manifests in an OpenShift release, which the cluster version operator applies with them
// every manifest it applies carries include.release.openshift.io/<cluster profile>=true, or it leaves the manifest out (library-go pkg/manifest/manifest.go)
// one with release.openshift.io/create-only=true it creates once and never updates (cluster-version-operator lib/resourceapply/interface.go)
const (
	openshiftIncludePrefix = "include.release.openshift.io/"
	openshiftCreateOnly    = "release.openshift.io/create-only"
)

// openshiftEvidence gives back the evidence that the cluster version operator applied o from the OpenShift release, or nil, its checked only on OpenShift
// it puts back any change to what it applies, so those are the platform's like the add-on manager's Reconcile objects
// a create-only object it creates for you to change, so its the platform's only while one manager has written it, once someone else has its your configuration and is exported
// objects the operators create themselves carry none of these annotations, theyre left to the other rules
func openshiftEvidence(o *resource.Object) map[string]string {
	ann := o.GetAnnotations()
	// the release's include annotation on the object, if any, the first in sorted order
	include := ""
	// going over the annotations in a stable order for an include one set to true
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if strings.HasPrefix(k, openshiftIncludePrefix) && ann[k] == "true" {
			include = k
			break
		}
	}
	// checking if no include annotation is on it, if so it isnt from the release
	if include == "" {
		return nil
	}
	// checking if its create-only, if so its the platform's only until someone else writes it
	if strings.EqualFold(ann[openshiftCreateOnly], "true") {
		var others []string
		// invoking writers to list who wrote it, the writers after the first, leaving out Kubernetes' own components, invoking IsSystemManager, its defined in owner.go
		if w := writers(o); len(w) > 1 {
			others = slices.DeleteFunc(w[1:], IsSystemManager)
		}
		// checking if anyone else wrote it, if so its your configuration, invoking AddFinding to say so, its defined in pkg/resource/resource.go
		if len(others) > 0 {
			o.AddFinding(snapshotv1alpha1.Severity_SEVERITY_INFO, "PLATFORM_OBJECT_CHANGED",
				"was created by OpenShift's release for you to change, and changed since by %s, so it is exported to keep the change", strings.Join(others, ", "))
			return nil
		}
		return map[string]string{include: "true", openshiftCreateOnly: "true"}
	}
	return map[string]string{include: "true"}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
