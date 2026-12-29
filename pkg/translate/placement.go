// rewrites where a Pod template asks to run, its node labels, node affinity and tolerations, for the target platform's nodes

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

// sourceValuedLabels are the well-known node labels every platform sets, with values that are the source's own, its instance types, zones, regions and node names
// no node on the target has those values, so a Pod that selects on one stays Pending, they go with a note
// the labels every platform sets with the same values, like kubernetes.io/arch, stay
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

// placement takes a patch, the object's reference and the object, and rewrites the node labels its Pod template selects on, in its nodeSelector and its nodeAffinity, and the tolerations it carries
// a node pool label keeps its pool name under the target's key, the target creating pools of the same names
// a spot label becomes the target's, with the toleration the target's spot taint needs
// a rule against spot stays off spot, as required node affinity on the target's spot labels
// any other node label of another platform goes, like a label whose values are the source's own instance types or zones, since no node on the target carries it, and the README says the placement was relaxed
func (t *translator) placement(p *Patch, ref string, o *unstructured.Unstructured) {
	// invoking podSpecPath to find where the Pod spec is in this kind of object, its defined below
	base, ok := podSpecPath(p.Kind)
	// checking if the kind has no Pod spec, if so theres no placement to rewrite
	if !ok {
		return
	}
	// at gives back a path under the Pod spec
	at := func(f ...string) []string { return append(append([]string{}, base...), f...) }
	sel, _, _ := unstructured.NestedStringMap(o.Object, at("nodeSelector")...)
	tols, _, _ := unstructured.NestedSlice(o.Object, at("tolerations")...)
	aff, _, _ := unstructured.NestedMap(o.Object, at("affinity", "nodeAffinity")...)
	// checking if the Pod spec selects on no label, carries no toleration and has no node affinity, if so it stays as it is
	if len(sel) == 0 && len(tols) == 0 && len(aff) == 0 {
		return
	}
	pl := &placer{t: t, p: p, ref: ref}
	path := "/" + joinPointer(base)
	// the nodeSelector, one value per label
	newSel := map[string]any{}
	selChanged := false
	// going through the labels in sorted order, so the ops and notes come out the same every run
	for _, k := range slices.Sorted(maps.Keys(sel)) {
		// checking if it keeps the Pods off spot, a nodeSelector can't say NotIn, so it moves to the required node affinity
		if t.antiSpot(k, "In", []string{sel[k]}) {
			pl.offSpot = true
			selChanged = true
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("spot label %s=%s stays off spot: on %s that's %s, moved to the required node affinity since a nodeSelector can't say NotIn", k, sel[k], t.tgt.Name, pl.offSpotText()))
			continue
		}
		// invoking label to work out what the target selects instead, its defined below
		nk, nop, nv, keep := pl.label(k, "In", []string{sel[k]})
		// checking if the target needs another operator, a nodeSelector only matches a value, so the label goes with a note
		if keep && nop != "In" {
			keep = false
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s=%s removed: on %s that's %s %s, which a nodeSelector can't say", k, sel[k], t.tgt.Name, nk, nop))
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s=%s is %s %s on %s; select it with node affinity to pin it again", ref, k, sel[k], nk, nop, t.tgt.Name))
		}
		// checking if the label goes or changes, if so the nodeSelector is rewritten
		if !keep || nk != k || nv[0] != sel[k] {
			selChanged = true
		}
		// checking if the label stays, under its old or new key
		if keep {
			newSel[nk] = nv[0]
		}
	}
	// the labels only the target's node autoprovisioner writes move to the required node affinity, where poolTwins ORs a node pool term with them, a nodeSelector can't OR
	var moved []any
	if t.twinsApply() {
		for _, k := range slices.Sorted(maps.Keys(newSel)) {
			v := fmt.Sprint(newSel[k])
			// invoking provisionerLabel and poolExpr, and checking if a node pool label can say the same, if not it stays in the nodeSelector, theyre defined in pooltwins.go
			if !t.provisionerLabel(k) {
				continue
			}
			if _, ok := pl.poolExpr(k, "In", []string{v}); !ok {
				pl.p.Why = append(pl.p.Why, fmt.Sprintf("%s=%s only matches nodes %s's node autoprovisioner makes: no node pool label says the same, so a node pool's nodes don't match it", k, v, t.tgt.Name))
				continue
			}
			moved = append(moved, map[string]any{"key": k, "operator": "In", "values": []any{v}})
			delete(newSel, k)
			selChanged = true
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s=%s moves to the required node affinity, so a term for %s's node pools can be ORed with it", k, v, t.tgt.Name))
		}
	}
	// checking if any label changed, if so the nodeSelector is written again with every label
	if selChanged {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/nodeSelector", Value: newSel})
	}
	// the nodeAffinity, the same rules for each of its expressions
	newAff, changed := aff, false
	// checking if theres a node affinity to rewrite
	if len(aff) > 0 {
		// invoking affinity to rewrite it, its defined below
		newAff, changed = pl.affinity(aff)
	}
	// checking if the selector kept the Pods off spot, if so each required term does now
	if pl.offSpot {
		newAff = pl.requireOffSpot(newAff)
		changed = true
		pl.affChanged = true
	}
	// invoking poolTwins for a term on the target's node pools beside each on its provisioner's labels, its defined in pooltwins.go
	if t.twinsApply() {
		if twinned, ok := pl.poolTwins(newAff, moved); ok {
			newAff = twinned
			changed = true
			pl.affChanged = true
		}
	}
	if changed {
		other, _, _ := unstructured.NestedMap(o.Object, at("affinity")...)
		// checking what is left, a new nodeAffinity is written, under a new affinity when there was none, or it goes alone when the affinity holds pod affinities too, or the affinity itself goes
		switch {
		case len(newAff) > 0 && len(other) == 0:
			p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/affinity", Value: map[string]any{"nodeAffinity": newAff}})
		case len(newAff) > 0:
			p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/affinity/nodeAffinity", Value: newAff})
		case len(other) > 1:
			p.Ops = append(p.Ops, Op{Op: "remove", Path: path + "/affinity/nodeAffinity"})
		default:
			p.Ops = append(p.Ops, Op{Op: "remove", Path: path + "/affinity"})
		}
	}
	// tolerations keyed by another platform's node labels go, like its spot or pool taints, the target's spot taint is tolerated when it has one
	// a toleration of another platform's GPU taint becomes one of the target's, unless it tolerates the target's too
	tn := t.tgt.Translate.Nodes
	var newTols []any
	tolsChanged := false
	// gpuFrom is the GPU taint a dropped toleration was for, as platform name and taint, and gpuKept is set when a kept one already tolerates the target's
	var gpuFrom []string
	gpuKept := false
	// going through the tolerations, keeping the ones that arent another platform's
	for _, tol := range tols {
		tm, _ := tol.(map[string]any)
		key, _ := tm["key"].(string)
		// checking if the target has a GPU taint and the toleration is for one
		if len(tn.GPUTaints) > 0 {
			// checking if it tolerates the target's own GPU taint, if so it stays as it is
			if slices.ContainsFunc(tn.GPUTaints, func(g string) bool { return tolerates(tm, g) }) {
				gpuKept = true
				newTols = append(newTols, tol)
				continue
			}
			// invoking foreignGPUTaint and checking if it tolerates another platform's GPU taint, if so it goes and the target's is tolerated instead, its defined below
			if name, g := t.foreignGPUTaint(tm); g != "" {
				gpuFrom = []string{name, g}
				tolsChanged = true
				continue
			}
		}
		// invoking NodeLabelOwners and foreign and checking if the key is another platform's, if so the toleration goes, theyre defined in pkg/capability/capability.go and translate.go
		if owners := t.m.NodeLabelOwners(key); key != "" && t.foreign(owners) {
			tolsChanged = true
			p.Why = append(p.Why, fmt.Sprintf("toleration for %s's taint %s removed: no %s node carries it", names(t.m, owners), key, t.tgt.Name))
			continue
		}
		// invoking poolToleration and checking if its keyed by the target's own pool label and the profile renames its pool, if so it tolerates the new pool, its defined below
		if to, ok := pl.poolToleration(tm); ok {
			nt := maps.Clone(tm)
			nt["value"] = to
			newTols = append(newTols, nt)
			tolsChanged = true
			p.Why = append(p.Why, fmt.Sprintf("toleration for %s=%s becomes one for %s=%s, the target profile's map.nodePools", key, tm["value"], key, to))
			continue
		}
		newTols = append(newTols, tol)
	}
	// checking if a label asked for spot capacity and the target's spot label comes with a taint, if so a toleration for it is added
	if pl.spot && len(tn.Spot) > 0 && tn.Spot[0].Taint {
		s := tn.Spot[0]
		newTols = append(newTols, map[string]any{"key": s.TaintedBy(), "operator": "Equal", "value": s.Value, "effect": "NoSchedule"})
		tolsChanged = true
		p.Why = append(p.Why, fmt.Sprintf("toleration for %s's spot taint %s=%s:NoSchedule added, so the Pods can schedule on spot nodes", t.tgt.Name, s.TaintedBy(), s.Value))
	}
	// checking if a toleration of another platform's GPU taint went and no kept one tolerates the target's, if so a toleration for the target's first GPU taint is added
	if gpuFrom != nil && !gpuKept {
		g := tn.GPUTaints[0]
		newTols = append(newTols, taintToleration(g))
		p.Why = append(p.Why, fmt.Sprintf("toleration for %s's GPU taint %s becomes one for %s's GPU taint %s, so the Pods can schedule on GPU nodes", gpuFrom[0], gpuFrom[1], t.tgt.Name, g))
	}
	// checking if the selector, the affinity and the tolerations are all as they were, if so the patch gets no placement op
	if !selChanged && !pl.affChanged && !tolsChanged {
		return
	}
	// checking if tolerations are left, if so theyre written again
	// otherwise, if there were tolerations, they all go
	if len(newTols) > 0 {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/tolerations", Value: newTols})
	} else if len(tols) > 0 {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: path + "/tolerations"})
	}
}

// placer holds one Pod template's placement as its rewritten, the patch it writes to and whether it asks for spot capacity
type placer struct {
	// the translation the rewrite belongs to
	t *translator
	// the patch the rewrite adds its ops and reasons to
	p *Patch
	// the object's reference, for the notes
	ref string
	// set when a label asks for spot capacity, so the target's spot toleration is added
	spot bool
	// set when a nodeSelector label keeps the Pods off spot, so the required node affinity does
	offSpot bool
	// set when the node affinity changed
	affChanged bool
	// the target's GPU count keys a no-GPU DoesNotExist became In 0 on, in the term being rewritten
	// a platform setting 0 may still have nodes without the label, AKS's node pools outside node auto-provisioning, so the term is written again with DoesNotExist
	gpuNone []string
}

// label takes a label key, the operator and the values its matched to, and works out what the target selects for it, the key, operator and values, and whether it stays
// keep false means it goes, since no node on the target carries it, and the README says the placement was relaxed
func (pl *placer) label(k, op string, values []string) (string, string, []string, bool) {
	t := pl.t
	tn := t.tgt.Translate.Nodes
	shown := k
	// checking if the label has values, if so theyre shown with its key
	if len(values) > 0 {
		shown = k + "=" + strings.Join(values, ",")
	}
	// invoking isPoolKey and foreign and checking if its another platform's node pool label and the target has one, if so it becomes the target's, theyre defined below and in translate.go
	if t.isPoolKey(k) && t.foreign(t.m.NodeLabelOwners(k)) && len(tn.Pools) > 0 {
		nk := tn.Pools[0]
		// invoking poolNames for the target's pool names, the profile's where it maps one, its defined below
		nv, kept, mapped := pl.poolNames(values)
		why := fmt.Sprintf("node pool label %s becomes %s", expr(k, op, values), expr(nk, op, nv))
		// checking if the profile mapped a pool, if so the reason names it
		if mapped {
			why += ", the target profile's map.nodePools"
		}
		// invoking poolsToCreate for the pools the target needs, only In asks for a pool, its defined below
		if create := pl.poolsToCreate(op, kept); len(create) == 1 {
			why += fmt.Sprintf(": create %s pool named %s", text.A(t.tgt.Name), create[0])
		} else if len(create) > 1 {
			why += fmt.Sprintf(": create %s pools named %s", t.tgt.Name, strings.Join(create, ","))
		}
		pl.p.Why = append(pl.p.Why, why)
		return nk, op, nv, true
	}
	// invoking gpuCountOf and foreign and checking if its another platform's GPU count label and the target has one, if so it becomes the target's, theyre defined below and in translate.go
	if src := t.gpuCountOf(k); src != nil && t.foreign(t.m.NodeLabelOwners(k)) && len(tn.GPUCount) > 0 {
		nk := tn.GPUCount[0]
		// invoking gpuCountOp for what the target's label says the same with, its defined below
		nop, nv := gpuCountOp(op, values, src.GPUCountZero, tn.GPUCountZero)
		why := fmt.Sprintf("GPU count label %s becomes %s", shown, nk)
		// checking if the operator changed, if so the reason says why, the two platforms mark nodes without GPUs differently
		if nop != op {
			how := "leaves it off nodes without GPUs"
			if tn.GPUCountZero {
				how = "sets it as 0 on nodes without GPUs, on the nodes that carry it"
			}
			why += " " + strings.TrimSpace(nop+" "+strings.Join(nv, ",")) + ", since " + t.tgt.Name + " " + how
		}
		// checking if a no-GPU DoesNotExist became In 0, if so its noted for affinity, which also asks for nodes without the label
		if tn.GPUCountZero && op == "DoesNotExist" && nop == "In" {
			pl.gpuNone = append(pl.gpuNone, nk)
		}
		pl.p.Why = append(pl.p.Why, why)
		return nk, nop, nv, true
	}
	// invoking spotOf and foreign and checking if its another platform's spot label and every value means spot, if so it becomes the target's spot label, theyre defined below and in translate.go
	if len(values) > 0 && t.foreign(t.m.NodeLabelOwners(k)) && len(tn.Spot) > 0 && !slices.ContainsFunc(values, func(v string) bool { return !t.spotOf(k, v) }) {
		s := tn.Spot[0]
		// checking if it asks for spot rather than against it, if so the target's spot taint must be tolerated
		if op == "In" {
			pl.spot = true
		}
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("spot label %s becomes %s=%s", shown, s.Key, s.Value))
		return s.Key, op, []string{s.Value}, true
	}
	// invoking instanceTypeKey and instanceTypes and checking if its an instance type label, if so each type becomes the target's nearest by vCPUs, memory and architecture, theyre defined in instancetypes.go
	if t.instanceTypeKey(k) {
		nv, why, ok := t.instanceTypes(op, values)
		// checking if every type has a close match, if so the label becomes the well-known one with the target's types
		if ok {
			// checking if any type changed, the target's own types stay as they are
			if why != "" {
				pl.p.Why = append(pl.p.Why, fmt.Sprintf("instance type label %s becomes %s=%s, the nearest %s types by vCPUs, memory and architecture: %s", shown, instanceTypeLabel, strings.Join(nv, ","), t.tgt.Name, why))
			}
			return instanceTypeLabel, op, nv, true
		}
		// checking if a type has no close match on the target, if so the label goes with a note saying which
		if why != "" {
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s removed: %s", shown, why))
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s matches no node, %s; ask for nodes with its vCPUs and memory on the target", pl.ref, shown, why))
			return "", "", nil, false
		}
	}
	// invoking shapeLabelOf and targetShapeLabel and checking if its another platform's vCPU, memory or family label and the target has one, if so it becomes the target's, theyre defined in instancetypes.go
	if src, from := t.shapeLabelOf(k); src != nil {
		if dst := t.targetShapeLabel(src.Of); dst != nil {
			// checking what it holds, vCPUs and MiB mean the same on every Karpenter provider, a family is mapped by its types
			switch {
			case src.Of != capability.ShapeFamily:
				what := map[string]string{capability.ShapeCPU: "vCPU label %s becomes %s, the same count of vCPUs", capability.ShapeMemory: "memory label %s becomes %s, the same MiB"}[src.Of]
				pl.p.Why = append(pl.p.Why, fmt.Sprintf(what, shown, dst.Key))
				return dst.Key, op, values, true
			case op == "Exists" || op == "DoesNotExist":
				pl.p.Why = append(pl.p.Why, fmt.Sprintf("instance family label %s %s becomes %s %s", k, op, dst.Key, op))
				return dst.Key, op, nil, true
			}
			nv, why, ok := t.families(src, from, dst, op, values)
			if ok {
				pl.p.Why = append(pl.p.Why, fmt.Sprintf("instance family label %s becomes %s=%s, the %s families with the same kinds of types, %s", shown, dst.Key, strings.Join(nv, ","), t.tgt.Name, why))
				return dst.Key, op, nv, true
			}
			if why != "" {
				pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s removed: %s", shown, why))
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s matches no node, %s; ask for the %s family you want by name", pl.ref, shown, why, t.tgt.Name))
				return "", "", nil, false
			}
		}
	}
	// checking if its a well-known label with the source's own values, if so it goes with a note saying what to ask for instead
	if todo, ok := sourceValuedLabels[k]; ok {
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s removed: its values are the source's own, no %s node has them", shown, t.tgt.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s is the source's own; %s", pl.ref, shown, todo))
		return "", "", nil, false
	}
	// invoking poolless and checking if its the platform's own pool label on a variant without node pools, like GKE Autopilot, if so it goes with a note, its defined in variant.go
	if t.poolless(k) {
		// invoking markPools so the profile's entries for these pools arent noted as matching nothing, its defined below
		pl.markPools(values)
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("node pool label %s removed: %s %s has no node pools to select", shown, t.tgt.Name, t.variant.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s %s manages the nodes, so %s matches no node; ask for the hardware another way, like a compute class", pl.ref, t.tgt.Name, t.variant.Name, shown))
		return "", "", nil, false
	}
	// checking if its the target's own pool label and the profile maps one of its pools, like within one cloud, if so the pools are renamed
	if t.isPoolKey(k) && !t.foreign(t.m.NodeLabelOwners(k)) {
		// checking if its Karpenter's NodePool label, if so the pin keeps its pools, the NodePools keep their names, a note says so for the entries it would have used
		if k == karpenterPoolLabel {
			if hit := pl.markPools(values); len(hit) > 0 {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s kept, since its NodePool keeps its name. The target profile's map.nodePools.%s isn't applied to Karpenter NodePool pins, so rename the NodePool and the pin together by hand", pl.ref, shown, strings.Join(hit, ",")))
			}
			return k, op, values, true
		}
		if nv, _, mapped := pl.poolNames(values); mapped {
			pl.p.Why = append(pl.p.Why, fmt.Sprintf("node pool label %s becomes %s, the target profile's map.nodePools", expr(k, op, values), expr(k, op, nv)))
			return k, op, nv, true
		}
	}
	// checking if its any other label of another platform, if so it goes with a note
	if t.foreign(t.m.NodeLabelOwners(k)) {
		// checking if its a pool label, if so the profile's entries for its pools arent noted as matching nothing
		if t.isPoolKey(k) {
			pl.markPools(values)
		}
		pl.p.Why = append(pl.p.Why, fmt.Sprintf("node label %s removed: no %s node carries it", shown, t.tgt.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: placement relaxed, %s has no %s equivalent; add %s node label to pin it again", pl.ref, shown, t.tgt.Name, text.A(t.tgt.Name)))
		return "", "", nil, false
	}
	return k, op, values, true
}

// karpenterPoolLabel is Karpenter's label naming a node's NodePool, a pool label on EKS and AKS whose pools are NodePool objects in the export
const karpenterPoolLabel = "karpenter.sh/nodepool"

// expr takes a label key, an operator and values and gives back how a reason shows them, key=values for In and the operator between them otherwise
func expr(k, op string, values []string) string {
	if op == "In" {
		return k + "=" + strings.Join(values, ",")
	}
	return strings.TrimSpace(k + " " + op + " " + strings.Join(values, ","))
}

// poolNames takes a pool label's values and gives back the target's pool names, each the profile's map.nodePools gives or the same name, the values it doesnt map, and whether any was mapped
func (pl *placer) poolNames(values []string) ([]string, []string, bool) {
	t := pl.t
	if t.profile == nil || len(t.profile.Map.NodePools) == 0 {
		return values, values, false
	}
	out := make([]string, 0, len(values))
	var kept []string
	mapped := false
	for _, v := range values {
		// checking if the profile names the pool's target, if so its marked used for the note on entries that matched nothing
		if to, ok := t.profile.Map.NodePools[v]; ok {
			t.used["nodePools/"+v] = true
			v = to
			mapped = true
		} else {
			kept = append(kept, v)
		}
		// checking if an earlier value already became the same pool, two source pools can map to one
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, kept, mapped
}

// poolsToCreate takes a pool label's operator and the values the profile doesnt map, and gives back the pools to create on the target, each once
// only In asks for a pool, and a value that's a map target is a pool the profile already says the target has
func (pl *placer) poolsToCreate(op string, kept []string) []string {
	if op != "In" {
		return nil
	}
	var out []string
	for _, v := range kept {
		// checking if its a pool the profile maps to, or one already listed, if so it isnt listed again
		if slices.Contains(out, v) || (pl.t.profile != nil && slices.Contains(slices.Collect(maps.Values(pl.t.profile.Map.NodePools)), v)) {
			continue
		}
		out = append(out, v)
	}
	return out
}

// markPools takes a pool label's values that the translation keeps or removes as they are, marks the profile's map.nodePools entries for them used, and gives back those entries
// the pin matched the entry, so the note on entries that matched nothing would be wrong
func (pl *placer) markPools(values []string) []string {
	t := pl.t
	if t.profile == nil {
		return nil
	}
	var hit []string
	for _, v := range values {
		if _, ok := t.profile.Map.NodePools[v]; ok {
			t.used["nodePools/"+v] = true
			hit = append(hit, v)
		}
	}
	return hit
}

// poolToleration takes a toleration and, within one cloud, renames the pool its value names when its keyed by the target's own pool label and the profile maps the pool, giving back the new value and whether it changed
// across clouds a toleration keyed by another platform's pool label goes, and Karpenter's NodePools keep their names
func (pl *placer) poolToleration(tm map[string]any) (string, bool) {
	t := pl.t
	key, _ := tm["key"].(string)
	v, _ := tm["value"].(string)
	if t.profile == nil || v == "" || key == karpenterPoolLabel || !t.isPoolKey(key) || t.foreign(t.m.NodeLabelOwners(key)) {
		return "", false
	}
	to, ok := t.profile.Map.NodePools[v]
	if !ok {
		return "", false
	}
	t.used["nodePools/"+v] = true
	return to, to != v
}

// affinity takes a nodeAffinity and rewrites its expressions by label's rules, giving back the new nodeAffinity and whether it changed
// required terms are ORed, so a term that loses all it asked for would now match any node, and the requirement is relaxed
// it goes, since a term left empty would match none
// a preference that loses all it asked for goes
func (pl *placer) affinity(aff map[string]any) (map[string]any, bool) {
	out := map[string]any{}
	// checking if theres a required node affinity
	if req, ok := aff["requiredDuringSchedulingIgnoredDuringExecution"].(map[string]any); ok {
		terms, _ := req["nodeSelectorTerms"].([]any)
		var newTerms []any
		emptied := false
		// going through its terms, rewriting each
		for _, term := range terms {
			tm, _ := term.(map[string]any)
			pl.gpuNone = nil
			// invoking expressions to rewrite the term, its defined below
			nt, had, left := pl.expressions(tm)
			// checking if the term asked for something and no longer does
			if had && !left {
				emptied = true
			}
			newTerms = append(newTerms, nt)
			// invoking gpuAbsentTerm for the same term on nodes without the GPU count label, terms are ORed, its defined below
			if twin := pl.gpuAbsentTerm(nt); twin != nil {
				newTerms = append(newTerms, twin)
			}
		}
		// checking if any term was emptied, if so the requirement goes with all its terms, otherwise its kept with the rewritten terms
		if emptied {
			pl.affChanged = true
			pl.p.Why = append(pl.p.Why, "the required node affinity is removed: one of its terms asked only for labels no node on the target has, so that term would now match any node")
		} else {
			r := maps.Clone(req)
			r["nodeSelectorTerms"] = newTerms
			out["requiredDuringSchedulingIgnoredDuringExecution"] = r
		}
	}
	// checking if there are preferred node affinities
	if prefs, ok := aff["preferredDuringSchedulingIgnoredDuringExecution"].([]any); ok {
		var newPrefs []any
		// going through the preferences, rewriting each
		for _, pr := range prefs {
			pm, _ := pr.(map[string]any)
			// checking if its a preference at all, a null item is skipped
			if pm == nil {
				continue
			}
			term, _ := pm["preference"].(map[string]any)
			pl.gpuNone = nil
			nt, had, left := pl.expressions(term)
			// checking if the preference asked for something and no longer does, if so it goes
			if had && !left {
				pl.affChanged = true
				continue
			}
			np := maps.Clone(pm)
			np["preference"] = nt
			newPrefs = append(newPrefs, np)
			// checking if theres the same preference on nodes without the GPU count label, if so its added with the same weight, no node matches both
			if twin := pl.gpuAbsentTerm(nt); twin != nil {
				tp := maps.Clone(pm)
				tp["preference"] = twin
				newPrefs = append(newPrefs, tp)
			}
		}
		// checking if any preference is left, if so theyre kept
		if len(newPrefs) > 0 {
			out["preferredDuringSchedulingIgnoredDuringExecution"] = newPrefs
		}
	}
	return out, pl.affChanged
}

// gpuAbsentTerm takes a rewritten term and gives back a copy with each no-GPU In 0 on the target's GPU count label as DoesNotExist, nil when the term had none
// the target sets the label as 0 only on the nodes that carry it, so nodes without GPUs either have it as 0 or dont have it
func (pl *placer) gpuAbsentTerm(term map[string]any) map[string]any {
	if len(pl.gpuNone) == 0 {
		return nil
	}
	exprs, _ := term["matchExpressions"].([]any)
	var out []any
	// going through the expressions, swapping each In 0 on a noted key for DoesNotExist
	for _, e := range exprs {
		em, _ := e.(map[string]any)
		if k, _ := em["key"].(string); slices.Contains(pl.gpuNone, k) && em["operator"] == "In" && fmt.Sprint(em["values"]) == "[0]" {
			out = append(out, map[string]any{"key": k, "operator": "DoesNotExist"})
			// a node pool's GPU node leaves the count off too, so the label the target writes on those is asked not to exist
			for _, l := range pl.t.tgt.Translate.Nodes.GPUPoolLabels {
				out = withExprs(out, []any{map[string]any{"key": l, "operator": "DoesNotExist"}})
			}
			continue
		}
		out = append(out, e)
	}
	nt := maps.Clone(term)
	nt["matchExpressions"] = out
	what := strings.Join(pl.gpuNone, ", ") + " DoesNotExist"
	if l := pl.t.tgt.Translate.Nodes.GPUPoolLabels; len(l) > 0 {
		what += " and " + strings.Join(l, ", ") + " DoesNotExist, which keeps their GPU nodes out"
	}
	pl.p.Why = append(pl.p.Why, fmt.Sprintf("the term is written again with %s, since %s's node pools outside node auto-provisioning leave the label off", what, pl.t.tgt.Name))
	pl.gpuNone = nil
	return nt
}

// expressions takes one node selector term and rewrites its matchExpressions, giving back the term, whether it asked for anything, and whether it still does
func (pl *placer) expressions(term map[string]any) (map[string]any, bool, bool) {
	exprs, _ := term["matchExpressions"].([]any)
	fields, _ := term["matchFields"].([]any)
	var newExprs []any
	// going through the expressions, rewriting each by label's rules
	for _, e := range exprs {
		em, _ := e.(map[string]any)
		k, _ := em["key"].(string)
		op, _ := em["operator"].(string)
		var values []string
		// collecting the expression's values as strings
		for _, v := range asSlice(em["values"]) {
			values = append(values, fmt.Sprint(v))
		}
		// checking if it keeps the Pods off spot, if so it becomes the target's spot labels NotIn spot
		if pl.t.antiSpot(k, op, values) {
			pl.affChanged = true
			shown := strings.TrimSpace(k + " " + op + " " + strings.Join(values, ","))
			why := fmt.Sprintf("spot label %s stays off spot: on %s that's %s", shown, pl.t.tgt.Name, pl.offSpotText())
			// invoking alsoOnDemand for the on-demand nodes the rule kept the Pods off too on the source, its defined below
			if also := pl.t.alsoOnDemand(k, op, values); also != "" {
				why += fmt.Sprintf(". On %s it also kept them off %s, which carry %s=%s. On %s it keeps them off spot only", pl.t.m.For(pl.t.from).Name, also, k, pl.t.spotKey(k).OnDemand, pl.t.tgt.Name)
			}
			pl.p.Why = append(pl.p.Why, why)
			newExprs = withExprs(newExprs, pl.offSpotExprs())
			continue
		}
		// invoking label to work out what the target selects instead, its defined above
		nk, nop, nv, keep := pl.label(k, op, values)
		// checking if the label goes, if so the expression goes with it
		if !keep {
			pl.affChanged = true
			continue
		}
		ne := maps.Clone(em)
		// checking if the key, operator or values changed, if so the expression gets the new ones
		if nk != k || nop != op || !slices.Equal(nv, values) {
			pl.affChanged = true
			ne["key"] = nk
			ne["operator"] = nop
			// checking if there are values, an Exists or DoesNotExist expression has none
			if len(nv) > 0 {
				ne["values"] = toAny(nv)
			} else {
				delete(ne, "values")
			}
		}
		newExprs = append(newExprs, ne)
	}
	nt := maps.Clone(term)
	// checking if any expression is left, if so theyre written, otherwise matchExpressions goes
	if len(newExprs) > 0 {
		nt["matchExpressions"] = newExprs
	} else {
		delete(nt, "matchExpressions")
	}
	had := len(exprs)+len(fields) > 0
	return nt, had, len(newExprs)+len(fields) > 0
}

// antiSpot takes a label key, operator and values and tells if they keep Pods off another platform's spot nodes, and the target has spot labels to say so
// In only on-demand values, like gke-spot=false or capacityType=ON_DEMAND, NotIn only spot values, or DoesNotExist on a label only spot nodes carry
// other values, like CAPACITY_BLOCK or reserved, are narrower pins and go through label
func (t *translator) antiSpot(k, op string, values []string) bool {
	if len(t.tgt.Translate.Nodes.Spot) == 0 || !t.foreign(t.m.NodeLabelOwners(k)) || len(values) == 0 && op != "DoesNotExist" {
		return false
	}
	spot := func(v string) bool { return t.spotOf(k, v) }
	onDemand := func(v string) bool { return t.onDemandOf(k, v) }
	switch op {
	case "In":
		return !slices.ContainsFunc(values, func(v string) bool { return !onDemand(v) })
	case "NotIn":
		// on a label only spot nodes carry, NotIn spot and on-demand values leaves the nodes without it, the on-demand ones
		if s := t.spotKey(k); s != nil && s.SpotOnly && slices.ContainsFunc(values, spot) {
			return !slices.ContainsFunc(values, func(v string) bool { return !spot(v) && !onDemand(v) })
		}
		return !slices.ContainsFunc(values, func(v string) bool { return !spot(v) })
	case "DoesNotExist":
		s := t.spotKey(k)
		return s != nil && s.SpotOnly
	}
	return false
}

// alsoOnDemand takes an anti-spot expression and gives back the on-demand nodes it kept Pods off too, those carrying a SpotOnly label anyway, empty when its none
// DoesNotExist leaves them out, and so does NotIn the label's on-demand value
func (t *translator) alsoOnDemand(k, op string, values []string) string {
	s := t.spotKey(k)
	if s == nil || !s.SpotOnly || s.OnDemandOn == "" || t.m.For(t.from) == nil {
		return ""
	}
	if op == "DoesNotExist" || op == "NotIn" && slices.Contains(values, s.OnDemand) {
		return s.OnDemandOn
	}
	return ""
}

// onDemandOf takes a label key and value and tells if they mark on-demand capacity on any platform
func (t *translator) onDemandOf(k, v string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(p capability.Platform) bool {
		return slices.ContainsFunc(p.Translate.Nodes.Spot, func(s capability.SpotLabel) bool { return s.Key == k && s.OnDemand != "" && s.OnDemand == v })
	})
}

// spotKey takes a label key and gives back the spot label of any platform with that key, nil when its none
func (t *translator) spotKey(k string) *capability.SpotLabel {
	for _, p := range t.m.Platforms {
		if i := slices.IndexFunc(p.Translate.Nodes.Spot, func(s capability.SpotLabel) bool { return s.Key == k }); i >= 0 {
			return &p.Translate.Nodes.Spot[i]
		}
	}
	return nil
}

// offSpotExprs gives back the expressions keeping Pods off the target's spot nodes, NotIn spot on each of its spot label keys
// NotIn matches a node without the label too, so every key is safe to ask, and Karpenter's nodes carry only its own
func (pl *placer) offSpotExprs() []any {
	var out []any
	seen := map[string]bool{}
	for _, s := range pl.t.tgt.Translate.Nodes.Spot {
		if seen[s.Key] {
			continue
		}
		seen[s.Key] = true
		out = append(out, map[string]any{"key": s.Key, "operator": "NotIn", "values": []any{s.Value}})
	}
	return out
}

// offSpotText gives back the target's off-spot expressions as text, for the reasons
func (pl *placer) offSpotText() string {
	var parts []string
	for _, e := range pl.offSpotExprs() {
		em := e.(map[string]any)
		parts = append(parts, fmt.Sprintf("%s NotIn %s", em["key"], em["values"].([]any)[0]))
	}
	return strings.Join(parts, " and ")
}

// requireOffSpot takes a nodeAffinity and gives it back with the off-spot expressions ANDed into each required term, or in a new term when it has none
func (pl *placer) requireOffSpot(aff map[string]any) map[string]any {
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
		exprs, _ := tm["matchExpressions"].([]any)
		fields, _ := tm["matchFields"].([]any)
		// checking if the term is null or empty, if so it matches no node and is kept as it is, the expressions ANDed in would make it match off-spot nodes
		if len(exprs) == 0 && len(fields) == 0 {
			newTerms = append(newTerms, term)
			continue
		}
		nt := maps.Clone(tm)
		nt["matchExpressions"] = withExprs(slices.Clone(exprs), pl.offSpotExprs())
		newTerms = append(newTerms, nt)
	}
	if len(newTerms) == 0 {
		newTerms = []any{map[string]any{"matchExpressions": pl.offSpotExprs()}}
	}
	req["nodeSelectorTerms"] = newTerms
	out["requiredDuringSchedulingIgnoredDuringExecution"] = req
	return out
}

// withExprs takes expressions and more, and appends each of the more not already there
func withExprs(exprs, more []any) []any {
	for _, m := range more {
		if !slices.ContainsFunc(exprs, func(e any) bool { return fmt.Sprint(e) == fmt.Sprint(m) }) {
			exprs = append(exprs, m)
		}
	}
	return exprs
}

// asSlice takes a value and gives it back as a slice, nil when it isnt one
func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// toAny takes strings and gives them back as a slice of any, the shape a patch value takes
func toAny(s []string) []any {
	out := make([]any, len(s))
	// copying each string into the new slice
	for i, v := range s {
		out[i] = v
	}
	return out
}

// podSpecPath takes a kind and gives back the path to the Pod spec in an object of that kind, and false for a kind with none
func podSpecPath(kind string) ([]string, bool) {
	// checking which kind it is, a Pod, a workload with a template, or a CronJob with a job template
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

// isPoolKey takes a label key and tells if it names a node pool on any platform
func (t *translator) isPoolKey(k string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(p capability.Platform) bool { return slices.Contains(p.Translate.Nodes.Pools, k) })
}

// gpuCountOf takes a label key and gives back the node translation of the platform whose GPU count label it is, nil when its none
func (t *translator) gpuCountOf(k string) *capability.NodeTranslation {
	// going through the platforms for the one listing the key
	for i := range t.m.Platforms {
		if n := &t.m.Platforms[i].Translate.Nodes; slices.Contains(n.GPUCount, k) {
			return n
		}
	}
	return nil
}

// gpuCountOp takes a GPU count expression and whether the source and the target set the label as 0 on nodes without GPUs, and gives back the target's operator and values
// where one leaves the label off and the other sets 0, nodes without GPUs are DoesNotExist on one and In 0 on the other, and nodes with GPUs Exists and Gt 0
// a count like In 1 or Gt 3 means the same on both
func gpuCountOp(op string, values []string, fromZero, toZero bool) (string, []string) {
	zero := slices.Equal(values, []string{"0"})
	// checking which way the marking changes, if at all, and what the expression asks for
	switch {
	case fromZero == toZero:
	case toZero && op == "DoesNotExist":
		return "In", []string{"0"}
	case toZero && op == "Exists":
		return "Gt", []string{"0"}
	case fromZero && op == "In" && zero:
		return "DoesNotExist", nil
	case fromZero && (op == "Gt" || op == "NotIn") && zero:
		return "Exists", nil
	}
	return op, values
}

// spotOf takes a label key and value and tells if they mark spot capacity on any platform
func (t *translator) spotOf(k, v string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(p capability.Platform) bool {
		return slices.ContainsFunc(p.Translate.Nodes.Spot, func(s capability.SpotLabel) bool { return s.Key == k && s.Value == v })
	})
}

// foreignGPUTaint takes a toleration and gives back the name of the first platform other than the target with a GPU taint it tolerates, and that taint, empty when its none
func (t *translator) foreignGPUTaint(tol map[string]any) (string, string) {
	// going through the other platforms and their GPU taints
	for _, p := range t.m.Platforms {
		// checking if its the target, its own GPU taints are kept
		if p.Distribution == t.to {
			continue
		}
		// checking each GPU taint, the first one tolerated is given back
		for _, g := range p.Translate.Nodes.GPUTaints {
			if tolerates(tol, g) {
				return p.Name, g
			}
		}
	}
	return "", ""
}

// splitTaint takes a taint as key=value:Effect, or key:Effect without a value, and gives back its key, value and effect
func splitTaint(taint string) (string, string, string) {
	kv, effect, _ := strings.Cut(taint, ":")
	k, v, _ := strings.Cut(kv, "=")
	return k, v, effect
}

// tolerates takes a toleration and a taint as key=value:Effect and tells if the toleration tolerates it, the way the scheduler matches them
// a toleration without a key tolerates every taint only with Exists, a wildcard like that tolerates any GPU taint, so it stays
func tolerates(tol map[string]any, taint string) bool {
	k, v, effect := splitTaint(taint)
	tk, _ := tol["key"].(string)
	op, _ := tol["operator"].(string)
	tv, _ := tol["value"].(string)
	te, _ := tol["effect"].(string)
	// checking if the toleration names another effect, an empty one matches every effect
	if te != "" && te != effect {
		return false
	}
	// checking if its an Exists, which matches the key alone, any key when it has none
	if op == "Exists" {
		return tk == "" || tk == k
	}
	return tk == k && tv == v
}

// taintToleration takes a taint as key=value:Effect and gives back the toleration for it, Exists when the taint has no value
func taintToleration(taint string) map[string]any {
	k, v, effect := splitTaint(taint)
	// checking if the taint has no value, if so the toleration matches the key alone
	if v == "" {
		return map[string]any{"key": k, "operator": "Exists", "effect": effect}
	}
	return map[string]any{"key": k, "operator": "Equal", "value": v, "effect": effect}
}

// joinPointer takes path parts and joins them into a JSON pointer, escaping each, escape is defined in translate.go
func joinPointer(parts []string) string {
	out := ""
	// adding each part after a slash, the first without one
	for i, p := range parts {
		// checking if its not the first part, if so a slash goes first
		if i > 0 {
			out += "/"
		}
		out += escape(p)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
