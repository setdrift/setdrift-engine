package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
)

// sourceValuedLabels are the well-known node labels every platform sets, with values that are the source's own: its instance types, zones, regions and node names
// no node on the target has those values, so a Pod that selects on one stays Pending; they go, with a note, the labels every platform sets with the same values, like kubernetes.io/arch, stay
// a new well-known label whose values differ by cloud goes here, with what to ask for on the target instead
var sourceValuedLabels = map[string]string{
	"node.kubernetes.io/instance-type":         "ask for nodes with that instance type's vCPUs and memory on the target, not its name",
	"beta.kubernetes.io/instance-type":         "ask for nodes with that instance type's vCPUs and memory on the target, not its name",
	"topology.kubernetes.io/zone":              "pin it to one of the target's zones if it must stay in one",
	"failure-domain.beta.kubernetes.io/zone":   "pin it to one of the target's zones if it must stay in one",
	"topology.kubernetes.io/region":            "the target cluster is in one region, so no pin is needed",
	"failure-domain.beta.kubernetes.io/region": "the target cluster is in one region, so no pin is needed",
	"kubernetes.io/hostname":                   "it names a node of the source cluster; pin it with a label of the target's nodes",
}

// placement rewrites the node labels a Pod template selects on, in its nodeSelector and its nodeAffinity, and the tolerations it carries
// a node pool label keeps its pool name under the target's key, the target creating pools of the same names
// a spot label becomes the target's, with the toleration the target's spot taint needs
// any other node label of another platform goes, like a label whose values are the source's own instance types or zones, since no node on the target carries it, and the README says the placement was relaxed
func (t *translator) placement(p *Patch, ref string, o *unstructured.Unstructured) {
	// invoking podSpecPath to find where the Pod spec is in this kind of object, its defined below
	base, ok := podSpecPath(p.Kind)
	if !ok {
		return
	}
	at := func(f ...string) []string { return append(append([]string{}, base...), f...) }
	sel, _, _ := unstructured.NestedStringMap(o.Object, at("nodeSelector")...)
	tols, _, _ := unstructured.NestedSlice(o.Object, at("tolerations")...)
	aff, _, _ := unstructured.NestedMap(o.Object, at("affinity", "nodeAffinity")...)
	if len(sel) == 0 && len(tols) == 0 && len(aff) == 0 {
		return
	}
	pl := &placer{t: t, p: p, ref: ref}
	path := "/" + joinPointer(base)
	// the nodeSelector, one value per label
	newSel := map[string]any{}
	selChanged := false
	for _, k := range slices.Sorted(maps.Keys(sel)) {
		// invoking label to work out what the target selects instead, its defined below
		nk, nv, keep := pl.label(k, "In", []string{sel[k]})
		if !keep || nk != k || nv[0] != sel[k] {
			selChanged = true
		}
		if keep {
			newSel[nk] = nv[0]
		}
	}
	if selChanged {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/nodeSelector", Value: newSel})
	}
	// the nodeAffinity, the same rules for each of its expressions
	if len(aff) > 0 {
		// invoking affinity to rewrite it, its defined below
		if newAff, changed := pl.affinity(aff); changed {
			other, _, _ := unstructured.NestedMap(o.Object, at("affinity")...)
			switch {
			case len(newAff) > 0:
				p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/affinity/nodeAffinity", Value: newAff})
			case len(other) > 1:
				p.Ops = append(p.Ops, Op{Op: "remove", Path: path + "/affinity/nodeAffinity"})
			default:
				p.Ops = append(p.Ops, Op{Op: "remove", Path: path + "/affinity"})
			}
		}
	}
	// tolerations of another platform's spot or pool taints go, the target's spot taint is tolerated when it has one
	tn := t.tgt.Translate.Nodes
	var newTols []any
	tolsChanged := false
	for _, tol := range tols {
		tm, _ := tol.(map[string]any)
		key, _ := tm["key"].(string)
		if key != "" && t.foreign(t.m.NodeLabelOwners(key)) {
			tolsChanged = true
			continue
		}
		newTols = append(newTols, tol)
	}
	if pl.spot && len(tn.Spot) > 0 && tn.Spot[0].Taint {
		s := tn.Spot[0]
		newTols = append(newTols, map[string]any{"key": s.Key, "operator": "Equal", "value": s.Value, "effect": "NoSchedule"})
		tolsChanged = true
		p.Why = append(p.Why, fmt.Sprintf("toleration for %s's spot taint %s=%s:NoSchedule added, so the Pods can schedule on spot nodes", t.tgt.Name, s.Key, s.Value))
	}
	if !selChanged && !pl.affChanged && !tolsChanged {
		return
	}
	if len(newTols) > 0 {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/tolerations", Value: newTols})
	} else if len(tols) > 0 {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: path + "/tolerations"})
	}
}

// placer is one Pod template's placement as it's rewritten, what it says and whether it asks for spot capacity
type placer struct {
	t          *translator
	p          *Patch
	ref        string
	spot       bool
	affChanged bool
}

// label works out what the target selects for one label, its key, the operator and the values it's matched to
// keep false means it goes, since nothing on the target carries it, and the README says the placement was relaxed
func (pl *placer) label(k, op string, values []string) (string, []string, bool) {
	t := pl.t
	tn := t.tgt.Translate.Nodes
	shown := k
	if len(values) > 0 {
		shown = k + "=" + strings.Join(values, ",")
	}
	// invoking isPoolKey to tell a node pool label of any platform, its defined below
	if t.isPoolKey(k) && t.foreign(t.m.NodeLabelOwners(k)) && len(tn.Pools) > 0 {
		nk := tn.Pools[0]
		if len(values) == 1 {
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("node pool label %s becomes %s=%s: create %s pool named %s", shown, nk, values[0], text.A(t.tgt.Name), values[0]))
		} else {
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("node pool label %s becomes %s with the same values: create %s pools of those names", shown, nk, t.tgt.Name))
		}
		return nk, values, true
	}
	// invoking spotOf to tell a spot label of any platform, its defined below, every value must be spot for it to mean spot
	if len(values) > 0 && t.foreign(t.m.NodeLabelOwners(k)) && len(tn.Spot) > 0 && !slices.ContainsFunc(values, func(v string) bool { return !t.spotOf(k, v) }) {
		s := tn.Spot[0]
		if op == "In" {
			pl.spot = true
		}
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("spot label %s becomes %s=%s", shown, s.Key, s.Value))
		return s.Key, []string{s.Value}, true
	}
	if todo, ok := sourceValuedLabels[k]; ok {
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s removed: its values are the source's own, no %s node has them", shown, t.tgt.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s is the source's own; %s", pl.ref, shown, todo))
		return "", nil, false
	}
	if t.foreign(t.m.NodeLabelOwners(k)) {
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s removed: no %s node carries it", shown, t.tgt.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s has no %s equivalent; add %s node label to pin it again", pl.ref, shown, t.tgt.Name, text.A(t.tgt.Name)))
		return "", nil, false
	}
	return k, values, true
}

// affinity rewrites a nodeAffinity's expressions by label's rules, giving back the new nodeAffinity and whether it changed
// required terms are ORed, so a term that loses all it asked for would now match any node, and the requirement as a whole is relaxed: it goes, since a term left empty would match none
// a preference that loses all it asked for goes
func (pl *placer) affinity(aff map[string]any) (map[string]any, bool) {
	out := map[string]any{}
	if req, ok := aff["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any); ok {
		terms, _ := req["nodeSelectorTerms"].([]any)
		var newTerms []any
		emptied := false
		for _, term := range terms {
			tm, _ := term.(map[string]any)
			nt, had, left := pl.expressions(tm)
			if had && !left {
				emptied = true
			}
			newTerms = append(newTerms, nt)
		}
		if emptied {
			pl.affChanged = true
			pl.p.Why = append(pl.p.Why, "the required node affinity is removed: one of its terms asked only for labels no node on the target has, so that term would now match any node")
		} else {
			r := maps.Clone(req)
			r["nodeSelectorTerms"] = newTerms
			out["requiredDuringSchedulingIgnoredDuringExecution"] = r
		}
	}
	if prefs, ok := aff["preferredDuringSchedulingIgnoredDuringExecution"].([]any); ok {
		var newPrefs []any
		for _, pr := range prefs {
			pm, _ := pr.(map[string]any)
			term, _ := pm["preference"].(map[string]any)
			nt, had, left := pl.expressions(term)
			if had && !left {
				pl.affChanged = true
				continue
			}
			np := maps.Clone(pm)
			np["preference"] = nt
			newPrefs = append(newPrefs, np)
		}
		if len(newPrefs) > 0 {
			out["preferredDuringSchedulingIgnoredDuringExecution"] = newPrefs
		}
	}
	return out, pl.affChanged
}

// expressions rewrites one node selector term's matchExpressions, giving back the term, whether it asked for anything, and whether it still does
func (pl *placer) expressions(term map[string]any) (map[string]any, bool, bool) {
	exprs, _ := term["matchExpressions"].([]any)
	fields, _ := term["matchFields"].([]any)
	var newExprs []any
	for _, e := range exprs {
		em, _ := e.(map[string]any)
		k, _ := em["key"].(string)
		op, _ := em["operator"].(string)
		var values []string
		for _, v := range asSlice(em["values"]) {
			values = append(values, fmt.Sprint(v))
		}
		nk, nv, keep := pl.label(k, op, values)
		if !keep {
			pl.affChanged = true
			continue
		}
		ne := maps.Clone(em)
		if nk != k || !slices.Equal(nv, values) {
			pl.affChanged = true
			ne["key"] = nk
			if len(nv) > 0 {
				ne["values"] = toAny(nv)
			}
		}
		newExprs = append(newExprs, ne)
	}
	nt := maps.Clone(term)
	if len(newExprs) > 0 {
		nt["matchExpressions"] = newExprs
	} else {
		delete(nt, "matchExpressions")
	}
	had := len(exprs)+len(fields) > 0
	return nt, had, len(newExprs)+len(fields) > 0
}

// asSlice gives back a value as a slice, nil when it isnt one
func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// toAny gives back strings as a slice of any, the shape a patch value takes
func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// podSpecPath gives back the path to the Pod spec in an object of this kind
func podSpecPath(kind string) ([]string, bool) {
	switch kind {
	case "Pod":
		return []string{"spec"}, true
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController":
		return []string{"spec", "template", "spec"}, true
	case "CronJob":
		return []string{"spec", "jobTemplate", "spec", "template", "spec"}, true
	}
	return nil, false
}

// isPoolKey tells if a label key names a node pool on any platform
func (t *translator) isPoolKey(k string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(p capability.Platform) bool { return slices.Contains(p.Translate.Nodes.Pools, k) })
}

// spotOf tells if a label marks spot capacity on any platform
func (t *translator) spotOf(k, v string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(p capability.Platform) bool {
		return slices.ContainsFunc(p.Translate.Nodes.Spot, func(s capability.SpotLabel) bool { return s.Key == k && s.Value == v })
	})
}

// joinPointer joins path parts into a JSON pointer
func joinPointer(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += "/"
		}
		out += escape(p)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
