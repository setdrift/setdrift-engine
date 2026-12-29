// warns about a kube-system ConfigMap the target platform keeps one of or reads, like EKS standard's or AKS's coredns and AKS's coredns-custom
// it comes over as it is, the warning says what to change

package translate

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
)

// ownConfigMaps takes the export's objects and adds a README note and a RESTORE.md warning for each kube-system ConfigMap the target keeps one of, or reads
// the target's own, from a source on the same platform, gets none, like EKS's coredns to another EKS standard cluster
func (t *translator) ownConfigMaps(objs []*unstructured.Unstructured) {
	variant := ""
	if t.variant != nil {
		variant = t.variant.Name
	}
	// the overlay lists the generic set's directories this many levels up
	up := strings.Repeat("../", strings.Count(t.r.Dir, "/")+1)
	for _, o := range objs {
		if o.GroupVersionKind().Group != "" || o.GetKind() != "ConfigMap" || o.GetNamespace() != "kube-system" {
			continue
		}
		ref := "ConfigMap kube-system/" + o.GetName()
		// checking if the target's variant reads it, like AKS's coredns-custom, from a source on another platform, or ignores it, like GKE Autopilot's kube-dns, from any source
		if rc := t.tgt.ReadConfigMap(variant, o.GetName()); rc != nil && (t.from != t.to || rc.Ignored) {
			data, _, _ := unstructured.NestedStringMap(o.Object, "data")
			if !rc.Applies(data) {
				continue
			}
			// the warning's values from the export are escaped for RESTORE.md's table, shellmd is defined in internal/shellmd
			t.r.Warnings = append(t.r.Warnings, Lost{What: shellmd.TextCell(ref), Why: sentence(rc.Why), ToDo: rc.Then})
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s comes over as it is. %s. RESTORE.md says what to do", ref, sentence(rc.Why)))
			continue
		}
		own := t.tgt.OwnConfigMap(variant, o.GetName())
		if own == nil || (t.from == t.to && own.Marks(o.GetLabels())) {
			continue
		}
		owner := strings.TrimSpace(t.tgt.Name + " " + own.Variant)
		// the export writes a ConfigMap to configmap/<name>.yaml in its namespace's directory
		todo := fmt.Sprintf("Take %s out of `namespaces/kube-system/kustomization.yaml`, which this overlay lists as %s, then %s", shellmd.InlineCode("configmap/"+o.GetName()+".yaml"), shellmd.InlineCode(up+"namespaces/kube-system"), own.Then)
		t.r.Warnings = append(t.r.Warnings, Lost{What: shellmd.TextCell(ref), Why: fmt.Sprintf("%s keeps a ConfigMap of this name (%s). %s", owner, own.What, sentence(own.Why)), ToDo: todo})
		// the DNS feature note says how to move the Corefile, so this one only points to RESTORE.md
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s comes over as it is, and %s keeps a ConfigMap of this name. %s. RESTORE.md says what to do", ref, owner, sentence(own.Why)))
	}
}

// sentence gives back s with its first letter capitalized
func sentence(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
