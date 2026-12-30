// gives a Pod template's required node affinity a second term for the target's node pools, beside each term that asks for labels only the target's node autoprovisioner writes
// nodeSelectorTerms are ORed, kubernetes/api@v0.35.0 core/v1/types.go:3739, so a Pod schedules on a node pool's node that matches the second as well as on a node the provisioner makes for the first
// Karpenter tries the terms in order, taking the next only when it can't meet one, kubernetes-sigs/karpenter@v1.16.0 pkg/controllers/provisioning/scheduling/preferences.go:74-85, so the provisioner's term comes first

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// provisionerLabel tells if a node label is one only the target's node autoprovisioner writes, so no node pool's node carries it
// Karpenter writes its own under karpenter.sh on every provider, kubernetes-sigs/karpenter@v1.16.0 pkg/apis/v1/labels.go:46-50, and a provider its own under its node class's group, the classes marked labels in the platform's YAML
func (t *translator) provisionerLabel(k string) bool {
	d, _, ok := strings.Cut(k, "/")
	if !ok {
		return false
	}
	return d == karpenterGroup || slices.ContainsFunc(t.tgt.Translate.Nodes.NodeClasses, func(c capability.NodeClass) bool { return c.Labels && c.Group == d })
}

// twinsApply tells if the node pool terms are written, only on a move to another platform, within one the source's pins are kept as the source had them
func (t *translator) twinsApply() bool {
	return t.from != t.to
}

// poolExpr takes an expression on a label only the target's provisioner writes and gives back the same ask on labels a node pool's nodes carry
// a nil expr with ok means it asks for nothing a node pool's node lacks, like an Exists on a vCPU label, so the node pool term leaves it out
// ok false means no node pool label says the same, like a GPU count on AKS, or a NodePool's own name, and the term gets no twin
func (pl *placer) poolExpr(k, op string, values []string) (map[string]any, bool) {
	t := pl.t
	tn := t.tgt.Translate.Nodes
	// DoesNotExist or NotIn on a label no node pool's node carries already matches every one of them, so it stays as it is
	if op == "DoesNotExist" || op == "NotIn" {
		ne := map[string]any{"key": k, "operator": op}
		if len(values) > 0 {
			ne["values"] = toAny(values)
		}
		return ne, true
	}
	// a spot label becomes the target's first spot label a node pool's nodes carry, its spot and on-demand values each mapped
	if i := slices.IndexFunc(tn.Spot, func(s capability.SpotLabel) bool { return s.Key == k }); i >= 0 {
		j := slices.IndexFunc(tn.Spot, func(s capability.SpotLabel) bool { return !t.provisionerLabel(s.Key) })
		if j < 0 || op != "In" {
			return nil, false
		}
		from, to := tn.Spot[i], tn.Spot[j]
		var nv []string
		for _, v := range values {
			switch {
			case v == from.Value:
				nv = appendNew(nv, to.Value)
				pl.spot = true
			case v == from.OnDemand && to.OnDemand != "":
				nv = appendNew(nv, to.OnDemand)
			default:
				return nil, false
			}
		}
		return map[string]any{"key": to.Key, "operator": op, "values": toAny(nv)}, true
	}
	// a GPU count of 0, on a platform that writes it on the provisioner's nodes without GPUs, is a node pool's node without the label
	if slices.Contains(tn.GPUCount, k) && tn.GPUCountZero && op == "In" && slices.Equal(values, []string{"0"}) {
		return map[string]any{"key": k, "operator": "DoesNotExist"}, true
	}
	// the provider's own instance type label becomes the well-known one, which every node carries with the same names
	if slices.Contains(tn.InstanceTypeLabels, k) {
		if op == "Exists" {
			return nil, true
		}
		return map[string]any{"key": instanceTypeLabel, "operator": op, "values": toAny(values)}, true
	}
	// a vCPU, memory or family label becomes the target's instance types with that shape, by the well-known label
	if i := slices.IndexFunc(tn.ShapeLabels, func(l capability.ShapeLabel) bool { return l.Key == k }); i >= 0 {
		// every node has a shape, so asking for one asks nothing of a node pool's node
		if op == "Exists" {
			return nil, true
		}
		names := shapeNames(&tn.ShapeLabels[i], tn.InstanceTypes, op, values)
		if len(names) == 0 {
			return nil, false
		}
		return map[string]any{"key": instanceTypeLabel, "operator": "In", "values": toAny(names)}, true
	}
	return nil, false
}

// shapeNames takes a shape label, the target's instance types and an expression and gives back the names of the types whose shape the expression matches
// only types the platform's YAML lists are named, so a node pool of another type matches the provisioner's term or none, never a wrong shape
func shapeNames(l *capability.ShapeLabel, shapes []capability.InstanceShape, op string, values []string) []string {
	var out []string
	for _, s := range shapes {
		for _, n := range s.Names {
			var v string
			switch l.Of {
			case capability.ShapeCPU:
				v = strconv.Itoa(s.VCPU)
			case capability.ShapeMemory:
				// Karpenter's memory labels hold MiB
				v = strconv.Itoa(int(s.MemoryGi * 1024))
			default:
				v = l.FamilyIn(n)
			}
			if v != "" && exprMatches(op, values, v) {
				out = appendNew(out, n)
			}
		}
	}
	return out
}

// exprMatches tells if a label's value v meets a node selector expression, as the scheduler reads In, NotIn, Gt and Lt
func exprMatches(op string, values []string, v string) bool {
	switch op {
	case "In":
		return slices.Contains(values, v)
	case "NotIn":
		return !slices.Contains(values, v)
	case "Gt", "Lt":
		if len(values) != 1 {
			return false
		}
		a, err1 := strconv.Atoi(v)
		b, err2 := strconv.Atoi(values[0])
		if err1 != nil || err2 != nil {
			return false
		}
		return op == "Gt" && a > b || op == "Lt" && a < b
	}
	return false
}

// poolTerm takes a required term and gives back its twin for the target's node pools, nil when it asks for none of the provisioner's labels or a node pool label can't say what one asks
// said is the provisioner's labels that kept it from a twin, for the reason
func (pl *placer) poolTerm(term map[string]any) (twin map[string]any, said []string) {
	exprs, _ := term["matchExpressions"].([]any)
	var out []any
	had := false
	for _, e := range exprs {
		em, _ := e.(map[string]any)
		k, _ := em["key"].(string)
		if !pl.t.provisionerLabel(k) {
			out = append(out, e)
			continue
		}
		had = true
		op, _ := em["operator"].(string)
		var values []string
		for _, v := range asSlice(em["values"]) {
			values = append(values, fmt.Sprint(v))
		}
		ne, ok := pl.poolExpr(k, op, values)
		if !ok {
			said = append(said, expr(k, op, values))
			continue
		}
		if ne != nil {
			out = withExprs(out, []any{ne})
		}
	}
	if !had || len(said) > 0 {
		return nil, said
	}
	// checking if every expression stays as it is, like a DoesNotExist, if so the term already matches the node pools
	if fmt.Sprint(out) == fmt.Sprint(exprs) {
		return nil, nil
	}
	nt := maps.Clone(term)
	if len(out) > 0 {
		nt["matchExpressions"] = out
	} else {
		delete(nt, "matchExpressions")
	}
	fields, _ := nt["matchFields"].([]any)
	// a twin asking for nothing would match every node, the provisioner's term asked only for what every node pool node has, so the requirement isnt relaxed by it
	if len(out)+len(fields) == 0 {
		return nil, nil
	}
	return nt, nil
}

// poolTwins takes the rewritten node affinity and the nodeSelector labels only the target's provisioner writes, moved out of the nodeSelector since a nodeSelector can't OR,
// and gives back the node affinity with each required term that asks for one of those labels followed by its node pool twin, and whether it changed
func (pl *placer) poolTwins(aff map[string]any, moved []any) (map[string]any, bool) {
	if len(moved) > 0 {
		aff = pl.requireExprs(aff, moved)
	}
	req, _ := aff["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)
	terms, _ := req["nodeSelectorTerms"].([]any)
	var newTerms []any
	changed := len(moved) > 0
	for _, term := range terms {
		tm, _ := term.(map[string]any)
		newTerms = append(newTerms, term)
		twin, said := pl.poolTerm(tm)
		if len(said) > 0 {
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("%s only matches nodes %s's node autoprovisioner makes: no node pool label says the same, so a node pool's nodes don't match it", strings.Join(said, ", "), pl.t.tgt.Name))
		}
		// checking if the twin is there already, from translating to the target before
		if twin == nil || slices.ContainsFunc(terms, func(o any) bool { return fmt.Sprint(o) == fmt.Sprint(twin) }) {
			continue
		}
		newTerms = append(newTerms, twin)
		changed = true
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("the required term on %s's node autoprovisioner's labels gets a second term on its node pools' labels, %s, terms are ORed so either kind of node schedules it", pl.t.tgt.Name, termText(twin)))
	}
	if !changed {
		return aff, false
	}
	out := maps.Clone(aff)
	r := maps.Clone(req)
	r["nodeSelectorTerms"] = newTerms
	out["requiredDuringSchedulingIgnoredDuringExecution"] = r
	return out, true
}

// requireExprs takes a nodeAffinity and gives it back with exprs ANDed into each required term, or in a new term when it has none
func (pl *placer) requireExprs(aff map[string]any, exprs []any) map[string]any {
	out := maps.Clone(aff)
	if out == nil {
		out = map[string]any{}
	}
	req, _ := out["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)
	req = maps.Clone(req)
	if req == nil {
		req = map[string]any{}
	}
	terms, _ := req["nodeSelectorTerms"].([]any)
	var newTerms []any
	for _, term := range terms {
		tm, _ := term.(map[string]any)
		have, _ := tm["matchExpressions"].([]any)
		fields, _ := tm["matchFields"].([]any)
		// checking if the term is null or empty, if so it matches no node and is kept as it is, the expressions ANDed in would make it match some
		if len(have) == 0 && len(fields) == 0 {
			newTerms = append(newTerms, term)
			continue
		}
		nt := maps.Clone(tm)
		nt["matchExpressions"] = withExprs(slices.Clone(have), exprs)
		newTerms = append(newTerms, nt)
	}
	if len(newTerms) == 0 {
		newTerms = []any{map[string]any{"matchExpressions": exprs}}
	}
	req["nodeSelectorTerms"] = newTerms
	out["requiredDuringSchedulingIgnoredDuringExecution"] = req
	return out
}

// termText writes a term's expressions for a reason, like kubernetes.azure.com/priority=spot and node.kubernetes.io/instance-type=Standard_D4s_v5
func termText(term map[string]any) string {
	var parts []string
	for _, e := range asSlice(term["matchExpressions"]) {
		em, _ := e.(map[string]any)
		k, _ := em["key"].(string)
		op, _ := em["operator"].(string)
		var values []string
		for _, v := range asSlice(em["values"]) {
			values = append(values, fmt.Sprint(v))
		}
		parts = append(parts, expr(k, op, values))
	}
	return strings.Join(parts, " and ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
