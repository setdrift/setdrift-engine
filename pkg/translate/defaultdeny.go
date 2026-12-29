// carries over a Pod label another platform reads to deny the Pod's traffic itself, like AKS's enable-default-deny, which no NetworkPolicy object shows
// the safe answer writes a NetworkPolicy that denies the same Pods' ingress and egress, so they aren't open on the target

package translate

import (
	"fmt"
	"slices"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// defaultDeny takes the export's objects and, for each Pod or Pod template carrying another platform's default-deny label, asks whether to write a NetworkPolicy denying the same, equivalent by default
// the policy selects the Pods by their other labels, or by the label itself when they have none, which then stays on them, cloudKeys keeps a label a selector selects on
func (t *translator) defaultDeny(objs []*unstructured.Unstructured) {
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		meta := append(slices.Clone(base[:len(base)-1]), "metadata")
		labels, _, _ := unstructured.NestedStringMap(o.Object, append(meta, "labels")...)
		for _, pl := range t.m.Platforms {
			// invoking readOnSource, only the source's own label denied anything there, its defined in access.go
			if !t.readOnSource(pl) {
				continue
			}
			for _, dd := range pl.Translate.DefaultDeny {
				v, ok := labels[dd.Label]
				want, _ := strconv.ParseBool(dd.Bool)
				// a value that doesn't parse turns nothing on, as Azure CNI reads it
				if got, err := strconv.ParseBool(v); !ok || err != nil || got != want {
					continue
				}
				ref := o.GetKind() + " " + qualified(o)
				what := fmt.Sprintf("%s carries %s: %s. On %s, %s. Nothing on %s reads it. equivalent writes a NetworkPolicy denying the same Pods' ingress and egress, add the policies they need beside it, and the target must enforce NetworkPolicies; accept-unenforced lets their traffic in and out freely", ref, dd.Label, v, pl.Name, dd.What, t.tgt.Name)
				if t.decide(Decision{Feature: "default-deny/" + o.GetKind() + "/" + qualified(o), What: what, Options: []string{Equivalent, AcceptUnenforced}, Default: Equivalent, Basis: Fingerprint(o.Object)}) != Equivalent {
					continue
				}
				sel := map[string]any{}
				for k, lv := range labels {
					if k != dd.Label {
						sel[k] = lv
					}
				}
				if len(sel) == 0 {
					sel[dd.Label] = v
				}
				name := o.GetName() + "-default-deny"
				t.r.Added = append(t.r.Added, &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
					"metadata": map[string]any{"name": name, "namespace": o.GetNamespace()},
					"spec": map[string]any{
						"podSelector": map[string]any{"matchLabels": sel},
						"policyTypes": []any{"Ingress", "Egress"},
					},
				}})
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: denied all ingress and egress on %s through %s, so the translation adds NetworkPolicy %s/%s selecting %s, which does the same on %s once it enforces NetworkPolicies", ref, pl.Name, dd.Label, o.GetNamespace(), name, formatParams(stringParams(sel)), t.tgt.Name))
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
