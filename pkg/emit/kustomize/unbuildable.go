// leaves out of a live export each object a kustomization would list whose label or annotation keys kustomize cant build
// it runs on the finished snapshot, so an object the export writes elsewhere, like a Secret under redacted/ or one the platform manages, is never counted

package kustomize

import (
	"encoding/json"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/collect"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// SkipUnbuildable takes a snapshot of a cluster and leaves out each resource a kustomization would list whose label or annotation keys kustomize reads as a number or true or false
// the API server takes a key like "9", kustomize writes it back unquoted and fails the whole build, so one object would break every later command
// each one left out gets a collect.UnbuildableKeys finding on the snapshot naming it and its keys, never their values
// it picks the resources as write does, invoking moveSecrets and partition, so a resource that goes to redacted/, cloud-resources/ or nowhere is kept as it is
func (e Emitter) SkipUnbuildable(s *snapshotv1alpha1.Snapshot) error {
	// invoking capability.Load for the cloud-resource operators partition holds back, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		return err
	}
	// invoking moveSecrets, exportPlatform and partition on a copy, the same steps write takes, all defined in this package
	moved, _ := moveSecrets(s)
	_, platDir := exportPlatform(moved)
	listed, _, _ := e.partition(moved, platDir, m)
	bad := map[string]bool{}
	// going through each resource a kustomization would list, noting the ones whose keys dont build
	for _, r := range listed {
		// checking if it goes to redacted/, invoking ReferenceOnly on the copy, where a workload whose values moved to a Secret is listed again, its defined in kustomize.go
		if ReferenceOnly(r) {
			continue
		}
		u := &unstructured.Unstructured{}
		// checking if the manifest reads, if not its keys cant be checked and its written as any other
		if json.Unmarshal([]byte(r.GetManifestJson()), &u.Object) != nil {
			continue
		}
		// invoking collect.BadKeys for the keys kustomize cant build, its defined in pkg/collect/files.go
		keys := collect.BadKeys(u)
		// checking if every key builds, if so its kept
		if len(keys) == 0 {
			continue
		}
		bad[resourceKey(r)] = true
		// saying why its left out and what to do
		s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: collect.UnbuildableKeys,
			Message: fmt.Sprintf("%s left out: kustomize reads a key of it as a number or true or false, so no build can include it; rename the key in the cluster, or apply the object with kubectl apply -f (%s)",
				resourceRef(r), strings.Join(keys, "; ")),
			Namespace: r.GetNamespace(), Kinds: []string{r.GetKind()}, Names: []string{r.GetName()}})
	}
	// checking if any was found, if not the snapshot stays as it is
	if len(bad) == 0 {
		return nil
	}
	kept := s.Resources[:0:0]
	// keeping every resource but the ones noted
	for _, r := range s.Resources {
		if !bad[resourceKey(r)] {
			kept = append(kept, r)
		}
	}
	s.Resources = kept
	return nil
}

// resourceKey names a resource by its apiVersion, kind, namespace and name, the same on the snapshot and moveSecrets' copy of it
func resourceKey(r *snapshotv1alpha1.Resource) string {
	return r.GetApiVersion() + "|" + r.GetKind() + "|" + r.GetNamespace() + "|" + r.GetName()
}

// resourceRef names a resource as resource.Object's Ref does, like ConfigMap shop/web or rbac.authorization.k8s.io/ClusterRole reader
func resourceRef(r *snapshotv1alpha1.Resource) string {
	gk := r.GetKind()
	// checking if the kind has a group, the core group has none and is left out
	if g, _, ok := strings.Cut(r.GetApiVersion(), "/"); ok {
		gk = g + "/" + gk
	}
	// checking if its namespaced, if so the namespace goes before the name
	if ns := r.GetNamespace(); ns != "" {
		return gk + " " + ns + "/" + r.GetName()
	}
	return gk + " " + r.GetName()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
