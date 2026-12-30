// carries over a Pod label another platform reads to deny the Pod's traffic itself, like AKS's enable-default-deny, which no NetworkPolicy object shows
// the safe answer writes a NetworkPolicy that denies the same Pods' ingress and egress, so they aren't open on the target

package translate

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// defaultDeny takes the export's objects and, for each Pod or Pod template carrying another platform's default-deny label, asks whether to write a NetworkPolicy denying the same
// the default is never what breaks something that worked on the source (owner, 12-29), so it follows what the source enforced
// equivalent for a Pod pinned to the nodes the platform enforces it on, which it denied there, accept-unenforced for one pinned off them or on a source with no such nodes, whose traffic was open there
// a source with such nodes and a Pod not pinned to them, or nodes the export didn't read, has no default, the decision lays out both outcomes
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
				where := formatParams(dd.Nodes) + " nodes"
				if dd.Mark != "" {
					where += " carrying " + dd.Mark
				}
				// invoking podPlacement and markedNodes for whether its Pods run only on the nodes the platform enforces it on and whether the source had any, theyre defined below
				placed := t.podPlacement(spec, dd.Nodes)
				marked, all := t.markedNodes(dd)
				def, enforced := "", ""
				switch {
				case placed == placedOff:
					def, enforced = AcceptUnenforced, fmt.Sprintf("Its Pods are pinned off %s nodes, so %s didn't enforce it and their traffic was open there. accept-unenforced, the default, keeps them open as they were", formatParams(dd.Nodes), pl.Name)
				// pinned to the mark on a source with none is asked, not accept-unenforced, a pool scaled to zero reads the same as no pool
				case marked == markedNone && dd.Mark != "" && markPinned(spec, dd.Mark):
					enforced = fmt.Sprintf("Its Pods are pinned to %s, but the source had none, so SetDrift can't tell where they ran. There's no default. Choose equivalent if they ran on such nodes, accept-unenforced if they didn't", where)
				case marked == markedNone:
					def, enforced = AcceptUnenforced, fmt.Sprintf("The source had no %s, so the label did nothing there and their traffic was open. accept-unenforced, the default, keeps them open as they were", where)
					t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: carries %s: %s, which did nothing on the source, it had no %s, so its Pods' traffic was open there and stays open", ref, dd.Label, v, where))
				// a Pod network of its own decides only where the label did something, so this comes after a source with no such nodes, review five L-a
				case slices.ContainsFunc(dd.UnsureWith, func(k string) bool { _, ok := labels[k]; return ok }):
					enforced = fmt.Sprintf("Its Pods carry %s, so they may take a virtual network interface of their own, and then %s doesn't read the label, their own network decides. There's no default. Choose equivalent if their traffic was denied there, accept-unenforced if it wasn't", strings.Join(slices.DeleteFunc(slices.Clone(dd.UnsureWith), func(k string) bool { _, ok := labels[k]; return !ok }), ", "), pl.Name)
				case placed == placedOn && marked == markedSome && (dd.Mark == "" || all || markPinned(spec, dd.Mark)):
					def, enforced = Equivalent, fmt.Sprintf("Its Pods are pinned to %s, so %s denied their traffic there. equivalent, the default, denies it on the target too", where, pl.Name)
				case marked == markedUnknown:
					enforced = fmt.Sprintf("The export didn't read the source's nodes, so SetDrift can't tell whether it had %s, where %s denied the Pods' traffic, or none, where their traffic was open. There's no default. Choose equivalent if they ran on such nodes, accept-unenforced if they didn't", where, pl.Name)
				default:
					enforced = fmt.Sprintf("The source had %s, but its Pods aren't pinned to them, by a selector, affinity or RuntimeClass SetDrift can resolve, so %s denied their traffic only if they ran there. There's no default. Choose equivalent if they ran on such nodes, accept-unenforced if they ran elsewhere", where, pl.Name)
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

// what the source's node counts say of the nodes a default-deny label is enforced on
const (
	markedUnknown = iota
	markedNone
	markedSome
)

// markedNodes takes a default-deny label, and tells if the source had nodes it's enforced on, none, or the export didn't read its nodes, and if every node of its OS was such a node
// a label with no mark is enforced on every node of its OS, so the source's nodes are taken to have it
func (t *translator) markedNodes(dd capability.PodDefaultDeny) (int, bool) {
	if dd.Mark == "" {
		return markedSome, true
	}
	if t.nodes == nil {
		return markedUnknown, false
	}
	os := dd.Nodes["kubernetes.io/os"]
	n := t.nodes.Marked[dd.Mark+" "+os]
	if n == 0 {
		return markedNone, false
	}
	total := 0
	for k, c := range t.nodes.Platforms {
		if strings.HasPrefix(k, os+"/") {
			total += c
		}
	}
	return markedSome, n >= total
}

// markPinned tells if a Pod spec pins its Pods to nodes carrying a label, whatever its value, by its node selector or every required node affinity term
func markPinned(spec map[string]any, key string) bool {
	if sel, _, _ := unstructured.NestedStringMap(spec, "nodeSelector"); sel != nil {
		if _, ok := sel[key]; ok {
			return true
		}
	}
	terms, _, _ := unstructured.NestedSlice(spec, "affinity", "nodeAffinity", "requiredDuringSchedulingIgnoredDuringExecution", "nodeSelectorTerms")
	return len(terms) > 0 && !slices.ContainsFunc(terms, func(term any) bool {
		m, _ := term.(map[string]any)
		exprs, _, _ := unstructured.NestedSlice(m, "matchExpressions")
		return !slices.ContainsFunc(exprs, func(e any) bool {
			em, _ := e.(map[string]any)
			vals, _, _ := unstructured.NestedStringSlice(em, "values")
			return em["key"] == key && (em["operator"] == "Exists" || (em["operator"] == "In" && len(vals) > 0))
		})
	})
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
