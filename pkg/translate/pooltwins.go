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

// poolExpr takes an expression on a label only the target's provisioner writes and gives back the same ask on labels a node pool's nodes carry, ANDed
// nil exprs with ok means it asks for nothing a node pool's node lacks, like an Exists on a vCPU label, so the node pool term leaves it out
// ok false means no node pool label says the same, like a GPU count on AKS, or a NodePool's own name, and the term gets no twin
func (pl *placer) poolExpr(k, op string, values []string) ([]any, bool) {
	t := pl.t
	tn := t.tgt.Translate.Nodes
	not := op == "DoesNotExist" || op == "NotIn"
	// DoesNotExist or NotIn on a label naming a pool, like a NodePool's, matches every node pool's node, none is in it, so it stays as it is
	if not && slices.Contains(tn.Pools, k) {
		ne := map[string]any{"key": k, "operator": op}
		if len(values) > 0 {
			ne["values"] = toAny(values)
		}
		return []any{ne}, true
	}
	// a spot label becomes the target's first spot label a node pool's nodes carry, its spot and on-demand values each mapped, In or NotIn
	if i := slices.IndexFunc(tn.Spot, func(s capability.SpotLabel) bool { return s.Key == k }); i >= 0 {
		j := slices.IndexFunc(tn.Spot, func(s capability.SpotLabel) bool { return !t.provisionerLabel(s.Key) })
		if j < 0 || op != "In" && op != "NotIn" {
			return nil, false
		}
		from, to := tn.Spot[i], tn.Spot[j]
		var nv []string
		for _, v := range values {
			switch {
			case v == from.Value:
				nv = appendNew(nv, to.Value)
				pl.spot = pl.spot || op == "In"
			case v == from.OnDemand && to.OnDemand != "":
				nv = appendNew(nv, to.OnDemand)
			default:
				return nil, false
			}
		}
		return []any{map[string]any{"key": to.Key, "operator": op, "values": toAny(nv)}}, true
	}
	// a GPU count of 0, on a platform that writes it on the provisioner's nodes without GPUs, is a node pool's node without the label and without the label the platform writes on its GPU nodes
	// a node pool's GPU node carries no count either, so the count alone would match it, and a platform writing no GPU label on its node pools gets no twin
	// a DoesNotExist on such a platform is the same ask, a node without the count, which on a node pool's GPU node it isn't
	if slices.Contains(tn.GPUCount, k) {
		none := op == "In" && slices.Equal(values, []string{"0"}) || op == "DoesNotExist"
		if !tn.GPUCountZero || !none || len(tn.GPUPoolLabels) == 0 {
			return nil, false
		}
		out := []any{map[string]any{"key": k, "operator": "DoesNotExist"}}
		for _, l := range tn.GPUPoolLabels {
			out = append(out, map[string]any{"key": l, "operator": "DoesNotExist"})
		}
		return out, true
	}
	// the provider's own instance type label becomes the well-known one, which every node carries with the same names, NotIn too
	if slices.Contains(tn.InstanceTypeLabels, k) {
		switch op {
		case "Exists":
			return nil, true
		case "In", "NotIn":
			return []any{map[string]any{"key": instanceTypeLabel, "operator": op, "values": toAny(values)}}, true
		}
		return nil, false
	}
	// a vCPU, memory or family label becomes the target's instance types with that shape, by the well-known label
	// a NotIn becomes the types whose shape it doesn't name, In, so a type the platform's YAML doesn't list never slips past the exclusion
	if i := slices.IndexFunc(tn.ShapeLabels, func(l capability.ShapeLabel) bool { return l.Key == k }); i >= 0 {
		// every node has a shape, so asking for one asks nothing of a node pool's node, and asking for none asks what no node is
		switch op {
		case "Exists":
			return nil, true
		case "DoesNotExist":
			return nil, false
		}
		names := shapeNames(&tn.ShapeLabels[i], tn.InstanceTypes, op, values)
		if len(names) == 0 {
			return nil, false
		}
		return []any{map[string]any{"key": instanceTypeLabel, "operator": "In", "values": toAny(names)}}, true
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

// poolTerm takes a required term and gives back the term itself, with the node pool labels of each exclusion on the provisioner's labels ANDed in, and its twin for the target's node pools,
// nil when it asks for none of the provisioner's labels, asks only for exclusions, or a node pool label can't say what one asks
// a NotIn or DoesNotExist on a provisioner label no node pool's node carries matches every one of them, so without the node pool labels ANDed into the term itself the exclusion is lost on them, terms being ORed
// said is the provisioner's labels that kept it from a twin, for the reason, and lost the exclusions no node pool label says, which node pool nodes match whatever they are
func (pl *placer) poolTerm(term map[string]any) (self, twin map[string]any, said, lost []string) {
	tn := pl.t.tgt.Translate.Nodes
	exprs, _ := term["matchExpressions"].([]any)
	var out, excl []any
	had := false
	for _, e := range exprs {
		em, _ := e.(map[string]any)
		k, _ := em["key"].(string)
		if !pl.t.provisionerLabel(k) {
			out = append(out, e)
			continue
		}
		op, _ := em["operator"].(string)
		var values []string
		for _, v := range asSlice(em["values"]) {
			values = append(values, fmt.Sprint(v))
		}
		exclusion := (op == "NotIn" || op == "DoesNotExist") && !slices.Contains(tn.Pools, k)
		had = had || !exclusion
		ne, ok := pl.poolExpr(k, op, values)
		switch {
		case !ok && exclusion:
			lost = append(lost, expr(k, op, values))
		case !ok:
			said = append(said, expr(k, op, values))
		case exclusion:
			excl = withExprs(excl, ne)
			out = withExprs(out, ne)
		default:
			out = withExprs(out, ne)
		}
	}
	self = term
	if len(excl) > 0 {
		self = maps.Clone(term)
		self["matchExpressions"] = withExprs(slices.Clone(exprs), excl)
	}
	if !had || len(said) > 0 || len(lost) > 0 {
		return self, nil, said, lost
	}
	// checking if every expression stays as it is, like a DoesNotExist, if so the term already matches the node pools
	if fmt.Sprint(out) == fmt.Sprint(exprs) {
		return self, nil, nil, nil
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
		return self, nil, nil, nil
	}
	return self, nt, nil, nil
}

// poolTwins takes the rewritten node affinity and the nodeSelector labels only the target's provisioner writes, moved out of the nodeSelector since a nodeSelector can't OR,
// and gives back the node affinity with each required term that asks for one of those labels followed by its node pool twin, and whether it changed
// an exclusion no node pool label can say is a decision with no default: as-is keeps the term, which node pool nodes match whatever they are, leave-out keeps node pool nodes out of it, by asking for the provisioner's own NodePool label
func (pl *placer) poolTwins(aff map[string]any, moved []any) (map[string]any, bool) {
	if len(moved) > 0 {
		aff = pl.requireExprs(aff, moved)
	}
	req, _ := aff["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any)
	terms, _ := req["nodeSelectorTerms"].([]any)
	var newTerms []any
	var lostAll []string
	changed := len(moved) > 0
	type termLost struct {
		at   int
		lost []string
	}
	var losing []termLost
	for _, term := range terms {
		tm, _ := term.(map[string]any)
		self, twin, said, lost := pl.poolTerm(tm)
		if fmt.Sprint(self) != fmt.Sprint(term) {
			changed = true
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("the required term's exclusions on %s's node autoprovisioner's labels are said on its node pools' labels too, %s, so a node pool's nodes are kept out the same way", pl.t.tgt.Name, termText(self)))
		}
		if len(lost) > 0 {
			losing = append(losing, termLost{len(newTerms), lost})
			lostAll = append(lostAll, lost...)
		}
		newTerms = append(newTerms, self)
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
	if len(losing) > 0 {
		slices.Sort(lostAll)
		lostAll = slices.Compact(lostAll)
		pool := karpenterGroup + "/nodepool"
		what := fmt.Sprintf("%s's required node affinity keeps nodes out with %s, labels only %s's node autoprovisioner writes. No node pool label says the same, and a node pool's nodes don't carry them, so they match it whatever they are. as-is writes the term as it is; leave-out keeps node pool nodes out of it, asking for %s Exists, so only the autoprovisioner's nodes, which carry the labels, match it",
			pl.ref, strings.Join(lostAll, ", "), pl.t.tgt.Name, pool)
		// an undecided one is written as leave-out writes it, so no node pool node gets what the source kept out until the choice is made
		if pl.t.decide(Decision{Feature: "node-exclusion/" + pl.p.Kind + "/" + qualifiedName(pl.p), What: what, Options: []string{AsIs, LeaveOut}, Basis: Fingerprint(lostAll)}) != AsIs {
			for _, l := range losing {
				tm, _ := newTerms[l.at].(map[string]any)
				nt := maps.Clone(tm)
				have, _ := tm["matchExpressions"].([]any)
				nt["matchExpressions"] = withExprs(slices.Clone(have), []any{map[string]any{"key": pool, "operator": "Exists"}})
				newTerms[l.at] = nt
			}
			changed = true
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("the required term keeping nodes out with %s asks for %s Exists, so a node pool's nodes, which don't carry them, don't match it", strings.Join(lostAll, ", "), pool))
		}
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
