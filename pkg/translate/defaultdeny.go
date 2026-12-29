// carries over a Pod label another platform reads to deny the Pod's traffic itself, like AKS's enable-default-deny, which no NetworkPolicy object shows
// the safe answer writes a NetworkPolicy that denies the same Pods' ingress and egress, so they aren't open on the target

package translate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// defaultDeny takes the export's objects and, for each Pod or Pod template carrying another platform's default-deny label, asks whether to write a NetworkPolicy denying the same
// the default follows what the source enforced: equivalent for a Pod pinned to the nodes the platform enforces it on, accept-unenforced for one that isn't, whose traffic was open there, so its not broken without a word
// the policy selects on the label itself and the Pod's other labels together, so it catches only these Pods, cloudKeys keeps a label a selector selects on
func (t *translator) defaultDeny(objs []*unstructured.Unstructured) {
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		meta := append(slices.Clone(base[:len(base)-1]), "metadata")
		labels, _, _ := unstructured.NestedStringMap(o.Object, append(meta, "labels")...)
		spec, _, _ := unstructured.NestedMap(o.Object, base...)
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
				// invoking podPlacement for whether its Pods run only on the nodes the platform enforces it on, shown off them, or can't be told, its defined below
				def, enforced := Equivalent, "so its traffic was denied there"
				switch t.podPlacement(spec, dd.Nodes) {
				case placedOff:
					def, enforced = AcceptUnenforced, fmt.Sprintf("Its Pods are pinned off %s nodes, so %s didn't enforce it and their traffic was open there. accept-unenforced, the default, keeps them open as they were", formatParams(dd.Nodes), pl.Name)
				case placedOn:
					if len(dd.Nodes) > 0 {
						enforced = fmt.Sprintf("Its Pods are pinned to %s nodes, so %s denied their traffic if they ran in such a node pool. equivalent, the default, denies it on the target too", formatParams(dd.Nodes), pl.Name)
					}
				default:
					enforced = fmt.Sprintf("SetDrift can't tell whether its Pods ran on %s nodes, by a selector, affinity or RuntimeClass it can't resolve or none at all, so it may have denied their traffic. equivalent, the default, denies it on the target, the safe reading; choose accept-unenforced if they ran elsewhere", formatParams(dd.Nodes))
				}
				what := fmt.Sprintf("%s carries %s: %s. On %s, %s. %s. Nothing on %s reads it. equivalent writes a NetworkPolicy denying the same Pods' ingress and egress, which blocks all their traffic until you add the policies they need, and the target must enforce NetworkPolicies; accept-unenforced writes none, so their traffic flows freely", ref, dd.Label, v, pl.Name, dd.What, enforced, t.tgt.Name)
				if t.decide(Decision{Feature: "default-deny/" + o.GetKind() + "/" + qualified(o), What: what, Options: []string{Equivalent, AcceptUnenforced}, Default: def, Basis: Fingerprint(o.Object)}) != Equivalent {
					continue
				}
				sel := map[string]any{}
				for k, lv := range labels {
					sel[k] = lv
				}
				name := o.GetName() + "-" + strings.ToLower(o.GetKind()) + "-default-deny"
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

// where a Pod spec places its Pods against some node labels
const (
	placedOn = iota + 1
	placedOff
	placedUnsure
)

// podPlacement takes a Pod spec and node labels, and tells if its Pods run only on nodes with all of them, shown off them by a label of a key they name, or neither, empty labels placing every Pod on
// the node selector counts with the scheduling.nodeSelector of the RuntimeClass it names, when the export holds that, and the required node affinity's terms, which are ORed, each must place it
// https://kubernetes.io/docs/concepts/containers/runtime-class/#scheduling read 2026-12-29
func (t *translator) podPlacement(spec map[string]any, nodes map[string]string) int {
	sel, _, _ := unstructured.NestedStringMap(spec, "nodeSelector")
	if sel == nil {
		sel = map[string]string{}
	}
	if rc, _, _ := unstructured.NestedString(spec, "runtimeClassName"); rc != "" {
		if obj := t.runtimeClasses[rc]; obj != nil {
			more, _, _ := unstructured.NestedStringMap(obj, "scheduling", "nodeSelector")
			for k, v := range more {
				sel[k] = v
			}
		}
	}
	terms, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	on := true
	for k, v := range nodes {
		if got, ok := sel[k]; ok {
			if got != v {
				return placedOff
			}
			continue
		}
		switch {
		case len(terms) > 0 && !slices.ContainsFunc(terms, func(term any) bool { return termPlaces(term, k, v) != placedOff }):
			return placedOff
		case len(terms) > 0 && !slices.ContainsFunc(terms, func(term any) bool { return termPlaces(term, k, v) != placedOn }):
		default:
			on = false
		}
	}
	if on {
		return placedOn
	}
	return placedUnsure
}

// termPlaces tells if a node selector term requires a label to be the value, In with it alone, rules it out, In without it or NotIn with it, or neither
func termPlaces(term any, k, v string) int {
	m, _ := term.(map[string]any)
	exprs, _, _ := unstructured.NestedSlice(m, "matchExpressions")
	for _, e := range exprs {
		em, _ := e.(map[string]any)
		if em["key"] != k {
			continue
		}
		vals, _, _ := unstructured.NestedStringSlice(em, "values")
		switch op := em["operator"]; {
		case op == "In" && slices.Equal(vals, []string{v}):
			return placedOn
		case op == "In" && !slices.Contains(vals, v), op == "NotIn" && slices.Contains(vals, v):
			return placedOff
		}
	}
	return placedUnsure
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
