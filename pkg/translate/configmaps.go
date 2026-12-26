// warns about a kube-system ConfigMap with the name of one the target platform keeps, like EKS standard's or AKS's coredns
// it comes over as it is, applying it replaces the platform's own, which can break what reads it, like cluster DNS

package translate

import (
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ownConfigMaps takes the export's objects and adds a README note and a RESTORE.md row for each kube-system ConfigMap the target's variant keeps one of
// the target platform's own, carried from a source on the same platform, isnt one, like EKS's coredns to another EKS standard cluster
func (t *translator) ownConfigMaps(objs []*unstructured.Unstructured) {
	variant := ""
	if t.variant != nil {
		variant = t.variant.Name
	}
	for _, o := range objs {
		// checking if its a kube-system ConfigMap
		if o.GroupVersionKind().Group != "" || o.GetKind() != "ConfigMap" || o.GetNamespace() != "kube-system" {
			continue
		}
		// invoking OwnConfigMap for the target's entry of that name, its defined in pkg/capability/clouds.go
		own := t.tgt.OwnConfigMap(variant, o.GetName())
		// checking if the target keeps none, or this is its own from the same platform
		if own == nil || (t.from == t.to && own.Marks(o.GetLabels())) {
			continue
		}
		owner := t.tgt.Name
		if own.Variant != "" {
			owner += " " + own.Variant
		}
		ref := "ConfigMap kube-system/" + o.GetName()
		why := fmt.Sprintf("It has the name of a ConfigMap %s keeps (%s). Applying it replaces %s's, which can break cluster DNS", owner, own.What, t.tgt.Name)
		t.r.Lost = append(t.r.Lost, Lost{What: ref, Why: why, ToDo: "Take it out of the apply and " + own.Then})
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s comes over as it is and has the name of a ConfigMap %s keeps (%s). Applying it replaces %s's, which can break cluster DNS. Take it out of the apply and %s. RESTORE.md says so too", ref, owner, own.What, t.tgt.Name, own.Then))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
