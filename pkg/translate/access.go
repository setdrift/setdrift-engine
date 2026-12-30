// carries over who a load balancer or Ingress lets in and whether it refuses plain HTTP, never dropping either as a setting
// a source range moves to the target's own range key, an access control the target has no key for, or one SetDrift doesn't know, is a decision whose default keeps it off the internet
// an HTTPS-only Ingress or Service is written HTTPS-only on the target, by the target's own keys, or asked about where the target can't do it

package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// the choices for the decisions here, besides internal, external and leave-out
const (
	// RangesOnly lets only a Service's source ranges reach its load balancer on AKS, keeping out the rest of the VNet, as EKS and GKE do
	RangesOnly = "ranges-only"
	// WithNetwork takes AKS's default, its VNet and peered VNets reach the load balancer beside the source ranges
	WithNetwork = "with-network"
	// AllowPlain serves plain HTTP on a target that can't refuse it, the source refused it
	AllowPlain = "allow-plain"
)

// sourceRangesKey is Kubernetes' own annotation for a Service's source ranges, which spec.loadBalancerSourceRanges wins over
// https://github.com/kubernetes/cloud-provider/blob/v0.36.8/service/helpers/helper.go#L61-L85
const sourceRangesKey = "service.beta.kubernetes.io/load-balancer-source-ranges"

// serviceAccessKey tells if a Service annotation is an access control of some platform's, or a load balancer annotation SetDrift knows nothing of, which serviceAccess handles rather than the dropped settings
func (t *translator) serviceAccessKey(k string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool {
		lb := &pl.Translate.LoadBalancer
		return capability.IsAccessKey(slices.DeleteFunc(slices.Clone(lb.Access), func(a capability.AccessKey) bool { return a.Widens }), k) || lb.Unread(k)
	})
}

// serviceAccess takes a load balancer Service's patch, ref, object, annotations and exposure, and carries over who it lets in, giving back the exposure to write and whether its left out
// its source ranges, from spec.loadBalancerSourceRanges or else the annotation, with another platform's range keys, go in spec.loadBalancerSourceRanges, the field every target reads
// EKS Auto Mode reads only the field, https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-nlb.html read 2026-12-29
// another platform's access control the target has no key for, or a load balancer key SetDrift doesn't know, is a decision, internal by default
// tgt are the target's own keys the target-access decision dropped, whose ranges count as the target's reading of an export that doesn't say its cloud
func (t *translator) serviceAccess(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string, exp string, tgt map[string]string) (string, bool) {
	spec, _, _ := unstructured.NestedStringSlice(o.Object, "spec", "loadBalancerSourceRanges")
	unknown := t.m.For(t.from) == nil
	ranges := slices.Clone(spec)
	from := "spec.loadBalancerSourceRanges"
	// checking if the field is empty, if so the annotation is read, as cloud-provider-aws and GKE do
	// a source that unions them, AKS, lets in both
	// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L56-L91
	union := false
	if src := t.m.For(t.from); src != nil {
		union = src.Translate.LoadBalancer.UnionRanges
	}
	if v := strings.TrimSpace(ann[sourceRangesKey]); v != "" && (len(ranges) == 0 || union) {
		if len(ranges) == 0 {
			from = sourceRangesKey
		} else {
			from += ", " + sourceRangesKey
		}
		ranges = append(ranges, capability.SplitRanges(v)...)
	}
	var blocked []capability.AccessHit
	// going through each platform's access keys on the Service, another's range keys add to the ranges, cloud-provider-azure unions them
	// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L58-L118
	// only the source's own keys narrowed anything there, another platform's are inert on it, an export from no known cloud counts every other platform's
	for _, pl := range t.m.Platforms {
		if !t.readOnSource(pl) {
			continue
		}
		for _, h := range capability.ReadAccess(pl.Translate.LoadBalancer.Access, ann) {
			if !t.foreign(t.m.ServiceAnnotationOwners(h.Key)) {
				continue
			}
			if h.IsRanges {
				// with no source cloud known theyre one cloud's reading, read with the others below
				if !unknown {
					ranges = append(ranges, h.Ranges...)
					from += ", " + h.Key
				}
				continue
			}
			blocked = append(blocked, h)
		}
	}
	// a load balancer annotation of another platform's that SetDrift knows nothing of may narrow who connects, so it counts as one with no equivalent
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if t.foreign(t.m.ServiceAnnotationOwners(k)) && slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return t.readOnSource(pl) && pl.Translate.LoadBalancer.Unread(k) }) {
			blocked = append(blocked, capability.AccessHit{Key: k, What: "is a load balancer annotation SetDrift doesn't know, so it may narrow who can connect"})
		}
	}
	// checking if the source cloud isn't known, if so the ranges are the ones every cloud's reading lets in, invoking unknownRanges, its defined below
	if unknown {
		var said string
		ranges, said = t.unknownRanges(spec, ann, tgt)
		if said != "" {
			from = said
		}
		// the valid ranges are already read, the invalid ones are asked about as before
		_, bad := capability.SplitValid(append(append(slices.Clone(spec), capability.SplitRanges(ann[sourceRangesKey])...), rangeValues(t.m, ann, tgt)...))
		ranges = append(ranges, bad...)
	}
	ranges = slices.Compact(slices.Sorted(slices.Values(ranges)))
	// a range that isn't a CIDR is copied nowhere and asked about, AKS reads it as denying all but the valid ones, the others refuse the list
	// within one cloud they're read the same way, so they stay as they are
	var invalid []string
	if t.from != t.to {
		ranges, invalid = capability.SplitValid(ranges)
	}
	if len(invalid) > 0 {
		blocked = append(blocked, invalidRanges(invalid))
	}
	// checking if the ranges differ from what the field holds, if so the field is written, and the annotation goes, the field wins over it everywhere
	if len(ranges) > 0 && !slices.Equal(ranges, slices.Sorted(slices.Values(spec))) {
		op := "add"
		if len(spec) > 0 {
			op = "replace"
		}
		vals := make([]any, len(ranges))
		for i, r := range ranges {
			vals[i] = r
		}
		p.Ops = append(p.Ops, Op{Op: op, Path: "/spec/loadBalancerSourceRanges", Value: vals})
		p.Why = append(p.Why, fmt.Sprintf("source ranges %s, from %s, written in spec.loadBalancerSourceRanges, the field %s reads", strings.Join(ranges, ", "), from, t.tgt.Name))
	}
	// with no valid range left the field goes, so the target's cloud isn't handed a list it refuses, the decision below keeps it internal
	if len(ranges) == 0 && len(invalid) > 0 && len(spec) > 0 {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/loadBalancerSourceRanges"})
	}
	if _, ok := ann[sourceRangesKey]; ok && (len(ranges) > 0 || len(invalid) > 0) {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(sourceRangesKey)})
	}
	// checking if the exposure waits for a decision, if so who it lets in is asked once it's known
	if exp == "" {
		return exp, false
	}
	// invoking rangesOnly for the target's own network, its defined below
	t.rangesOnly(p, ref, o, ann, ranges)
	if len(blocked) == 0 {
		return exp, false
	}
	return t.askAccess("service-access/"+qualified(o), p, ref, "load balancer", exp, blocked, o.Object)
}

// rangesOnly takes a Service's patch, ref, object, annotations and source ranges, and on a target whose source ranges still let its own network in, like AKS's VNet, asks whether to keep it out, as the source did
// the default keeps it out, the source's posture, an earlier translation's or the source's own annotation already written is left
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/accesscontrol.go#L219-L227
func (t *translator) rangesOnly(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string, ranges []string) {
	ro := t.tgt.Translate.LoadBalancer.RangesOnly
	if ro == nil || len(ranges) == 0 || t.from == t.to {
		return
	}
	if strings.EqualFold(ann[ro.Annotation], ro.Value) {
		return
	}
	what := fmt.Sprintf("%s lets in only %s on %s. %s. ranges-only writes %s: %q so only the ranges get in, as on %s; with-network lets the VNet in too", ref, strings.Join(ranges, ", "), t.sourceName(), ro.What, ro.Annotation, ro.Value, t.sourceName())
	if t.decide(Decision{Feature: "source-ranges/" + qualified(o), What: what, Options: []string{RangesOnly, WithNetwork}, Default: RangesOnly, Basis: Fingerprint(o.Object)}) != RangesOnly {
		return
	}
	if len(ann) == 0 && !hasAddedAnnotations(p) {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
	}
	p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(ro.Annotation), Value: ro.Value})
	p.Why = append(p.Why, fmt.Sprintf("annotation %s: %q added, so only the source ranges reach it%s", ro.Annotation, ro.Value, t.decidedHow("source-ranges/"+qualified(o))))
}

// TargetAccessFeature starts the decision on the target's own access and exposure keys carried by an object from a source of no known cloud, then its kind and name
const TargetAccessFeature = "target-access/"

// the choices for it besides internal, the default
const (
	// AsWritten keeps the target's own keys and the exposure they say, as the export has them
	AsWritten = "as-written"
	// DropKeys drops them and keeps the object internal, with only the source ranges the export's other keys give
	DropKeys = "drop-keys"
)

// targetKeysOf gives back, sorted, the target's own keys an object carries that may change who reaches it, every key of the target's load balancer namespace whose access effect isn't neutral
// its access keys, its exposure keys, the type that picks its controller and every widening setting, like GKE's global access, a key of the namespace the catalog doesn't list counts, as widening
func (t *translator) targetKeysOf(ann map[string]string, ingress bool) []string {
	// invoking AccessChangingKeysOf for them, its defined in pkg/capability/effects.go
	return t.m.AccessChangingKeysOf(ann, t.to, ingress)
}

// unknownKeys is what the target-access decision did to an object, its choice, empty when nothing was asked, and for internal the target's keys it dropped, whose ranges count as the target's own reading
type unknownKeys struct {
	choice string
	gone   map[string]string
}

// annotationSet is one map of annotations on an object a target's controller reads, where it sits and whether its an Ingress's
type annotationSet struct {
	path    []string
	ingress bool
}

// annotationSets gives back the maps of annotations a target's load balancer or Ingress controller reads on an object, by its kind, none for another kind
// a Gateway's own and its spec.infrastructure.annotations, which Gateway API implementations copy onto the load balancer Service they make
// https://gateway-api.sigs.k8s.io/reference/spec/#gatewayinfrastructure
func annotationSets(o *unstructured.Unstructured) []annotationSet {
	gvk := o.GroupVersionKind()
	switch gvk.Group + "/" + gvk.Kind {
	case "/Service":
		return []annotationSet{{path: []string{"metadata", "annotations"}}}
	case "networking.k8s.io/Ingress":
		return []annotationSet{{path: []string{"metadata", "annotations"}, ingress: true}}
	case "gateway.networking.k8s.io/Gateway":
		return []annotationSet{{path: []string{"metadata", "annotations"}}, {path: []string{"spec", "infrastructure", "annotations"}}}
	}
	return nil
}

// unknownSourceKeys takes an object's patch, ref and the object, from an export that doesn't say its cloud, and asks once about the target's own keys it carries that may change who reaches it, on a Service, an Ingress or a Gateway
// it runs before the kind's handler, so no early return there skips it, whatever its class or type
// nothing says whether the source read them, and a key may narrow who connects or widen it, so neither keeping nor dropping them is safe alone
// internal, the default, drops them, keeps the object internal and carries every CIDR they name into the target's source ranges, as narrow as every reading of the export allows, so it never comes out public
// as-written keeps them and the exposure they say, drop-keys drops them and stays internal with the source ranges the rest of the export gives
// it gives back the object as the decision leaves it, a copy when keys were dropped, and what it did
func (t *translator) unknownSourceKeys(p *Patch, ref string, o *unstructured.Unstructured) (*unstructured.Unstructured, unknownKeys) {
	if t.m.For(t.from) != nil || t.from == t.to {
		return o, unknownKeys{}
	}
	type found struct {
		set  annotationSet
		ann  map[string]string
		keys []string
	}
	var all []found
	var names []string
	for _, set := range annotationSets(o) {
		ann, _, _ := unstructured.NestedStringMap(o.Object, set.path...)
		// invoking targetKeysOf for the target's own keys that may change who reaches it, its defined above
		if keys := t.targetKeysOf(ann, set.ingress); len(keys) > 0 {
			all = append(all, found{set, ann, keys})
			names = append(names, keys...)
		}
	}
	if len(all) == 0 {
		return o, unknownKeys{}
	}
	kind := o.GetKind()
	what := fmt.Sprintf("%s carries %s's own annotations that can change who reaches it (%s), and the export doesn't say which cloud it came from, so SetDrift can't tell whether anything there read them. Carried, %s's controller applies them, and each may let in more clients than the source did or fewer. internal drops them and keeps it internal, with the source ranges every reading of the export allows, its CIDRs included; as-written keeps them and the exposure they say; drop-keys drops them and keeps it internal with only the export's other source ranges", ref, t.tgt.Name, strings.Join(names, ", "), t.tgt.Name)
	choice := t.decide(Decision{Feature: TargetAccessFeature + kind + "/" + qualified(o), What: what, Options: []string{Internal, AsWritten, DropKeys}, Default: Internal, Basis: Fingerprint(o.Object)})
	if choice == AsWritten {
		p.Why = append(p.Why, fmt.Sprintf("annotations %s kept, as decided", strings.Join(names, ", ")))
		return o, unknownKeys{choice: choice}
	}
	out, gone := o.DeepCopy(), map[string]string{}
	for _, f := range all {
		left := maps.Clone(f.ann)
		for _, k := range f.keys {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/" + strings.Join(f.set.path, "/") + "/" + escape(k)})
			delete(left, k)
			if f.set.path[0] == "metadata" {
				gone[k] = f.ann[k]
			}
		}
		_ = unstructured.SetNestedStringMap(out.Object, left, f.set.path...)
	}
	// invoking gatewayInternal for a Gateway, whose handler writes nothing, its defined below
	if kind == "Gateway" {
		t.gatewayInternal(p, out)
	}
	p.Why = append(p.Why, fmt.Sprintf("annotations %s removed and the %s kept internal, as decided: nothing shows the source read them", strings.Join(names, ", "), strings.ToLower(kind)))
	if choice != Internal {
		gone = nil
	}
	return out, unknownKeys{choice: Internal, gone: gone}
}

// gatewayInternal takes a Gateway's patch and the Gateway as the target-access decision left it, and writes the target's internal load balancer annotations in its spec.infrastructure.annotations, which the implementations that make a load balancer Service copy onto it
// without them a target whose default is public, like AKS, would make it public
func (t *translator) gatewayInternal(p *Patch, o *unstructured.Unstructured) {
	want := t.tgt.Translate.LoadBalancer.Internal
	if len(want) == 0 {
		return
	}
	infra, hasInfra, _ := unstructured.NestedMap(o.Object, "spec", "infrastructure")
	ann, hasAnn, _ := unstructured.NestedStringMap(o.Object, "spec", "infrastructure", "annotations")
	vals := map[string]any{}
	for k, v := range want {
		vals[k] = v
	}
	switch {
	case !hasInfra || infra == nil:
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/infrastructure", Value: map[string]any{"annotations": vals}})
	case !hasAnn:
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/infrastructure/annotations", Value: vals})
	default:
		for _, k := range slices.Sorted(maps.Keys(want)) {
			if ann[k] != want[k] {
				p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/infrastructure/annotations/" + escape(k), Value: want[k]})
			}
		}
	}
	p.Why = append(p.Why, fmt.Sprintf("spec.infrastructure.annotations %s written, so the load balancer it makes on %s is internal", strings.Join(slices.Sorted(maps.Keys(want)), ", "), t.tgt.Name))
}

// TargetRangesFeature starts the decision on an object from an export that doesn't say its cloud whose target range key and other source ranges let in no address in common, then its kind and name
const TargetRangesFeature = "target-ranges/"

// WriteRanges writes the CIDRs the target's own range key named, the ranges the target's controller would have read
const WriteRanges = "write-ranges"

// disjointRanges takes an object's patch, ref, kind and object, the target's range key it carried and its CIDRs, and the other source ranges, which let in no address in common with them, and asks, with no default, whether to write the key's CIDRs or leave the object out
// either reading may be the one the source applied, and no range carries both, so SetDrift doesn't pick
// it tells if the key's CIDRs are written, false when it's left out or still waits for the choice
func (t *translator) disjointRanges(p *Patch, ref, kind string, o *unstructured.Unstructured, key string, ranges, other []string) bool {
	what := fmt.Sprintf("%s carries %s's own %s (%s), and the export doesn't say which cloud it came from. Its other source ranges (%s) let in no address in common with them, so no range carries what the source surely allowed. There's no default. write-ranges writes %s, the ranges %s's controller reads; leave-out leaves it for you to write the ranges it should have", ref, t.tgt.Name, key, strings.Join(ranges, ", "), strings.Join(other, ", "), strings.Join(ranges, ", "), t.tgt.Name)
	switch t.decide(Decision{Feature: TargetRangesFeature + kind + "/" + qualified(o), What: what, Options: []string{WriteRanges, LeaveOut}, Basis: Fingerprint(o.Object)}) {
	case WriteRanges:
		p.Why = append(p.Why, fmt.Sprintf("source ranges %s, from %s, written, as decided", strings.Join(ranges, ", "), key))
		return true
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
	}
	return false
}

// unknownRanges reads the source ranges of a Service from an export that doesn't say its cloud, as narrow as every reading of it allows
// each cloud reads them its own way, EKS and GKE the field or else Kubernetes' annotation, AKS both with its own range key, and a cloud's range key counts only on that cloud, so each reading that narrows anything is made and the ranges every one of them lets in are kept
// tgt are the target's own keys the decision dropped, read as the target would, nil when they're not read
// it gives back the ranges and what they came from
// they're never empty when any reading narrows: every reading holds the field's or annotation's ranges, and with neither only AKS's reading, which unions its own key with them, narrows, so TestUnknownRangesNeverEmpty holds it
func (t *translator) unknownRanges(spec []string, ann, tgt map[string]string) (ranges []string, from string) {
	annot := capability.SplitRanges(strings.TrimSpace(ann[sourceRangesKey]))
	base := spec
	if len(base) == 0 {
		base = annot
	}
	readings := [][]string{base}
	var said []string
	if len(spec) > 0 {
		said = append(said, "spec.loadBalancerSourceRanges")
	}
	if len(annot) > 0 {
		said = append(said, sourceRangesKey)
	}
	for _, pl := range t.m.Platforms {
		read := ann
		switch {
		case pl.Distribution == t.to && tgt == nil:
			continue
		case pl.Distribution == t.to:
			read = tgt
		}
		lb := &pl.Translate.LoadBalancer
		r := slices.Clone(base)
		if lb.UnionRanges {
			r = append(slices.Clone(spec), annot...)
		}
		for _, h := range capability.ReadAccess(lb.Access, read) {
			if h.IsRanges {
				r = append(r, h.Ranges...)
				said = append(said, h.Key)
			}
		}
		readings = append(readings, r)
	}
	var narrowing [][]string
	for _, r := range readings {
		if v, _ := capability.SplitValid(r); len(v) > 0 {
			narrowing = append(narrowing, v)
		}
	}
	if len(narrowing) == 0 {
		return nil, ""
	}
	ranges = narrowing[0]
	for _, r := range narrowing[1:] {
		ranges = intersectRanges(ranges, r)
	}
	return ranges, strings.Join(slices.Compact(said), ", ") + ", as narrow as every reading of them allows"
}

// rangeValues gives back every range the range keys of any cloud name in ann and tgt
func rangeValues(m *capability.Map, ann, tgt map[string]string) []string {
	var out []string
	for _, pl := range m.Platforms {
		for _, a := range []map[string]string{ann, tgt} {
			for _, h := range capability.ReadAccess(pl.Translate.LoadBalancer.Access, a) {
				out = append(out, h.Ranges...)
			}
		}
	}
	return out
}

// intersectRanges gives back the CIDRs both lists let in, each the narrower of two that overlap, sorted, none inside another
func intersectRanges(a, b []string) []string {
	var out []string
	for _, x := range a {
		px, err := netip.ParsePrefix(x)
		if err != nil {
			continue
		}
		for _, y := range b {
			py, err := netip.ParsePrefix(y)
			if err != nil || !px.Overlaps(py) {
				continue
			}
			if px.Bits() >= py.Bits() {
				out = append(out, px.Masked().String())
			} else {
				out = append(out, py.Masked().String())
			}
		}
	}
	out = slices.Compact(slices.Sorted(slices.Values(out)))
	// one inside another of the list lets in nothing more, so it goes
	return slices.DeleteFunc(slices.Clone(out), func(x string) bool {
		px := netip.MustParsePrefix(x)
		return slices.ContainsFunc(out, func(y string) bool {
			py := netip.MustParsePrefix(y)
			return y != x && py.Bits() < px.Bits() && py.Contains(px.Addr())
		})
	})
}

// readOnSource tells if a platform's keys were read on the source, its own platform's, or every platform's but the target's for an export of a cluster on no known cloud
func (t *translator) readOnSource(pl capability.Platform) bool {
	if pl.Distribution == t.to {
		return false
	}
	return t.m.For(t.from) == nil || pl.Distribution == t.from
}

// sourceName gives back the source platform's name, or the source's for an export of a cluster on no known cloud
func (t *translator) sourceName() string {
	if src := t.m.For(t.from); src != nil {
		return src.Name
	}
	return "the source"
}

// askAccess asks what to do with a load balancer or Ingress whose access controls the target has no key for, giving back the exposure to write and whether its left out
// an internal one defaults to internal, and is never offered external; a public one has no default, internal would cut off clients the source let in, and external would let in everyone
func (t *translator) askAccess(feature string, p *Patch, ref, kind, exp string, blocked []capability.AccessHit, basis any) (string, bool) {
	var said []string
	for _, h := range blocked {
		said = append(said, h.Key+" "+h.What)
	}
	opts, def := []string{Internal, External}, Internal
	what := fmt.Sprintf("%s's %s lets in only some clients on %s: %s. %s has no key for that. internal keeps it off the internet, so only the target's own network reaches it; external makes it public, so restrict who reaches it yourself first; leave-out leaves it out", ref, kind, t.sourceName(), strings.Join(said, "; "), t.tgt.Name)
	// checking if its internal on the source, if so it can't become public, internal keeps it inside the network
	if exp == Internal {
		opts = []string{Internal, LeaveOut}
		what = fmt.Sprintf("%s's internal %s lets in only some clients on %s: %s. %s has no key for that. internal keeps it internal, so every host in the target's network reaches it, restrict that yourself; leave-out leaves it out", ref, kind, t.sourceName(), strings.Join(said, "; "), t.tgt.Name)
	} else {
		opts, def = append(opts, LeaveOut), ""
	}
	switch t.decide(Decision{Feature: feature, What: what, Options: opts, Default: def, Basis: Fingerprint(basis)}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return "", true
	case External:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is public on %s with nothing narrowing who connects, as decided. Restrict it by hand before you point clients at it", ref, t.tgt.Name))
		return External, false
	case Internal:
		if exp != Internal {
			p.Why = append(p.Why, fmt.Sprintf("internal, as decided, since %s has no key for who it let in", t.tgt.Name))
		}
		return Internal, false
	}
	// with no choice yet the translation waits, its read on as internal so every other ask about it is raised in the same run
	return Internal, false
}

// serviceTLS takes a load balancer Service's patch, ref, object and annotations, and when another platform's load balancer terminated TLS on its every port and the target's can't, asks, giving back whether its left out
// a Service whose every port was TLS refused plain connections, and the target's load balancer would pass them through to the Pods
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/service/model_build_listener.go#L132-L146
func (t *translator) serviceTLS(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string) bool {
	if t.tgt.Translate.LoadBalancer.TLS != nil {
		return false
	}
	for _, pl := range t.m.Platforms {
		tls := pl.Translate.LoadBalancer.TLS
		if tls == nil || !t.readOnSource(pl) || strings.TrimSpace(ann[tls.Certificate]) == "" || !t.foreign(t.m.ServiceAnnotationOwners(tls.Certificate)) {
			continue
		}
		// invoking allTLS for whether every TCP port was TLS, its defined below
		if !allTLS(o, ann[tls.Ports]) {
			continue
		}
		what := fmt.Sprintf("%s's load balancer served only TLS on %s, with %s, so it refused plain connections. %s's load balancer can't terminate TLS, it passes connections to the Pods as they come. allow-plain serves it so, make the Pods serve TLS themselves first; leave-out leaves it out", ref, pl.Name, tls.Certificate, t.tgt.Name)
		// no default, leaving it out breaks what it served and allow-plain is less secure than the source, so neither keeps what the source built
		feature := "https-only/" + "Service/" + qualified(o)
		if t.decide(Decision{Feature: feature, What: what, Options: []string{LeaveOut, AllowPlain}, Basis: Fingerprint(o.Object)}) == LeaveOut {
			p.Delete = true
			p.Why = append(p.Why, "left out"+t.decidedHow(feature)+": "+what)
			return true
		}
		return false
	}
	return false
}

// allTLS takes a Service and its ssl-ports value, and tells if every TCP port is in it, unset or * is every port
func allTLS(o *unstructured.Unstructured, ports string) bool {
	ps := capability.SplitRanges(ports)
	if len(ps) == 0 || slices.Contains(ps, "*") {
		return true
	}
	list, _, _ := unstructured.NestedSlice(o.Object, "spec", "ports")
	for _, it := range list {
		m, _ := it.(map[string]any)
		if proto, _ := m["protocol"].(string); proto != "" && proto != "TCP" {
			continue
		}
		name, _ := m["name"].(string)
		port := fmt.Sprint(m["port"])
		if !slices.Contains(ps, name) && !slices.Contains(ps, port) {
			return false
		}
	}
	return true
}

// ingressAccess takes an Ingress's patch, ref, object, the controller serving it on the source and its exposure, and carries over who it lets in
// it gives back the exposure to write, the annotations the target's controller needs for it and whether its left out
// its source ranges go in the target's range key, anything else, or ranges on a target with none, is a decision
// the members of its IngressGroup share its load balancer, so what each sets for the whole load balancer counts too, its own rules' sign-in and conditions only for its own
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_builder.go#L425-L470, a listener's CIDRs and prefix lists, the first member's, conflicting ones build nothing
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer_addons.go#L36-L80, the web ACL of any member
func (t *translator) ingressAccess(p *Patch, ref string, o *unstructured.Unstructured, s *capability.IngressServed, exp string) (string, map[string]string, bool) {
	if s == nil || s.Reader == nil {
		return exp, nil, false
	}
	// invoking memberAccess for what the Ingress itself sets, its defined below
	own := t.memberAccess(o, s, false)
	blocked := own.blocked
	var sets [][]string
	if len(own.ranges) > 0 {
		sets = append(sets, own.ranges)
	}
	// invoking IngressGroupMembers for the rest of its group, its defined in pkg/capability/ingress.go
	for _, mo := range t.m.IngressGroupMembers(s, o.Object, t.ingressFacts) {
		mu := &unstructured.Unstructured{Object: mo}
		ms := t.m.IngressServedBy(mo, t.from, t.ingressFacts)
		if ms == nil || ms.Reader == nil {
			continue
		}
		ma := t.memberAccess(mu, ms, true)
		for _, h := range ma.blocked {
			h.Key = "IngressGroup member " + qualified(mu) + "'s " + h.Key
			blocked = append(blocked, h)
		}
		if len(ma.ranges) > 0 {
			sets = append(sets, ma.ranges)
		}
	}
	var ranges []string
	for i, rs := range sets {
		rs = slices.Compact(slices.Sorted(slices.Values(rs)))
		if i == 0 {
			ranges = rs
			continue
		}
		if !slices.Equal(ranges, rs) {
			blocked = append(blocked, capability.AccessHit{Key: "source ranges", What: fmt.Sprintf("differ across its IngressGroup (%s and %s), so the controller built no load balancer for them. None are carried over", strings.Join(ranges, ", "), strings.Join(rs, ", "))})
			ranges = nil
			break
		}
	}
	add := map[string]string{}
	if len(ranges) > 0 {
		if k := t.tgt.Translate.Ingress.SourceRanges; k != "" {
			add[k] = strings.Join(ranges, ",")
		} else {
			blocked = append(blocked, capability.AccessHit{Key: "source ranges", What: strings.Join(ranges, ", ")})
		}
	}
	if len(blocked) == 0 {
		return exp, add, false
	}
	exp, gone := t.askAccess("ingress-access/"+qualified(o), p, ref, "Ingress", exp, blocked, o.Object)
	return exp, add, gone
}

// memberRead is who one Ingress lets in, its valid source ranges and its other access controls
type memberRead struct {
	ranges  []string
	blocked []capability.AccessHit
}

// memberAccess takes an Ingress and the controller serving it, and reads who it lets in, from its annotations, its rules' backend Services, its IngressClassParams and its backends' BackendConfigs
// for another member of an IngressGroup only what applies to the whole load balancer is read, its rules' own sign-in and conditions aren't
// an annotation of the controller's family that no list reads is asked about, it may narrow who connects
func (t *translator) memberAccess(o *unstructured.Unstructured, s *capability.IngressServed, groupOnly bool) memberRead {
	r := s.Reader
	ann := o.GetAnnotations()
	var keys, svcKeys []capability.AccessKey
	for _, k := range r.Access {
		switch {
		case groupOnly && k.Rule:
		case k.Service && !groupOnly:
			svcKeys = append(svcKeys, k)
		default:
			keys = append(keys, k)
		}
	}
	hits := capability.ReadAccess(keys, ann)
	// invoking serviceAuth, paramsAccess and backendConfigAccess for the rules' Services, the params and the BackendConfigs, theyre defined below
	hits = append(hits, t.serviceAuth(o, r, svcKeys)...)
	hits = append(t.paramsAccess(s), hits...)
	if !groupOnly {
		hits = append(hits, t.backendConfigAccess(o, r.Access)...)
	}
	for _, k := range sortedAnnotations(ann) {
		if r.Unread(k) {
			hits = append(hits, capability.AccessHit{Key: k, What: "is an annotation of " + r.Controller + " SetDrift doesn't know, so it may narrow who can connect"})
		}
	}
	var out memberRead
	var ranges []string
	paramsRanges := false
	for _, h := range hits {
		switch {
		// the params' ranges win over the annotation's, the AWS Load Balancer Controller reads the annotation only when the params hold none
		// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_listener.go#L268-L276
		case h.IsRanges && strings.HasPrefix(h.Key, "params."):
			ranges, paramsRanges = h.Ranges, true
		case h.IsRanges && !paramsRanges:
			ranges = append(ranges, h.Ranges...)
		case h.IsRanges:
		default:
			out.blocked = append(out.blocked, h)
		}
	}
	// a range that isn't a CIDR fails the source's controller or cloud, so its copied nowhere, and asked about
	var invalid []string
	out.ranges, invalid = capability.SplitValid(ranges)
	if len(invalid) > 0 {
		out.blocked = append(out.blocked, invalidRanges(invalid))
	}
	return out
}

// sortedAnnotations gives back an annotation map's keys, sorted
func sortedAnnotations(ann map[string]string) []string {
	return slices.Sorted(maps.Keys(ann))
}

// serviceAuth takes an Ingress, the controller reading it and the access keys it reads off a backend Service too, and reads them for each of its rules
// a rule forwarding to one Service reads them off that Service over the Ingress, the Service's winning, any other rule off the Ingress alone, and every rule's restriction counts
// a rule naming use-annotation forwards as its actions annotation says, and one forwarding to a single Service reads that Service the same way
// a Service the export doesn't hold, or an action that's missing or doesn't parse, may narrow who connects, so its asked about
// so is an annotation of the controller's family on a Service it reads that SetDrift doesn't know
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/enhanced_backend_builder.go#L129-L150
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/enhanced_backend_builder.go#L201-L220
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/enhanced_backend_builder.go#L302-L313
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/algorithm/maps.go#L23-L35
func (t *translator) serviceAuth(o *unstructured.Unstructured, r *capability.IngressReader, keys []capability.AccessKey) []capability.AccessHit {
	if len(keys) == 0 {
		return nil
	}
	ann := o.GetAnnotations()
	bs := ingressBackends(o)
	if len(bs) == 0 {
		return capability.ReadAccess(keys, ann)
	}
	var out []capability.AccessHit
	add := func(h capability.AccessHit) {
		if !slices.ContainsFunc(out, func(x capability.AccessHit) bool { return x.Key == h.Key }) {
			out = append(out, h)
		}
	}
	for _, b := range bs {
		merged := map[string]string{}
		for k, v := range ann {
			if capability.IsAccessKey(keys, k) {
				merged[k] = v
			}
		}
		// invoking forwardService for the Services the rule forwards to, and the one whose sign-in counts, its defined below
		name, all, hit := forwardService(r, ann, b)
		if hit != nil {
			add(*hit)
		}
		var svc *unstructured.Unstructured
		for _, n := range all {
			sv := t.services[o.GetNamespace()+"/"+n]
			if sv == nil {
				add(capability.AccessHit{Key: "Service " + n, What: "isn't in the export, and its annotations may narrow who can connect"})
				continue
			}
			if n == name {
				svc = sv
			}
			for _, k := range sortedAnnotations(sv.GetAnnotations()) {
				if n == name && capability.IsAccessKey(keys, k) {
					merged[k] = sv.GetAnnotations()[k]
				}
				if r.Unread(k) {
					add(capability.AccessHit{Key: "Service " + n + "'s " + k, What: "is an annotation of " + r.Controller + " SetDrift doesn't know, so it may narrow who can connect"})
				}
			}
		}
		for _, h := range capability.ReadAccess(keys, merged) {
			if svc != nil {
				if v, ok := svc.GetAnnotations()[h.Key]; ok && v == merged[h.Key] {
					h.Key = "Service " + name + "'s " + h.Key
				}
			}
			add(h)
		}
	}
	return out
}

// forwardService takes the controller reading an Ingress, its annotations and one of its backends, and gives back the one Service whose sign-in the rule reads, empty for an action forwarding elsewhere or to several, and every Service it forwards to
// a use-annotation backend's action that's missing or doesn't parse gives back a hit, the source's controller refused it or served a 503, and SetDrift can't tell which Service it meant
func forwardService(r *capability.IngressReader, ann map[string]string, b backend) (string, []string, *capability.AccessHit) {
	if b.portName != "use-annotation" {
		return b.service, []string{b.service}, nil
	}
	// the actions key is in the controller's first family, alb.ingress.kubernetes.io/
	key := r.Family[0] + "actions." + b.service
	v, ok := ann[key]
	var action struct {
		Type          string `json:"type"`
		ForwardConfig *struct {
			TargetGroups []struct {
				ServiceName *string `json:"serviceName"`
			} `json:"targetGroups"`
		} `json:"forwardConfig"`
	}
	if !ok || json.Unmarshal([]byte(v), &action) != nil {
		return "", nil, &capability.AccessHit{Key: key, What: "is missing or doesn't parse, so SetDrift can't read which Service the rule forwards to, and that Service's annotations may narrow who can connect"}
	}
	if action.Type != "forward" || action.ForwardConfig == nil {
		return "", nil, nil
	}
	var all []string
	for _, tg := range action.ForwardConfig.TargetGroups {
		if tg.ServiceName != nil && !slices.Contains(all, *tg.ServiceName) {
			all = append(all, *tg.ServiceName)
		}
	}
	if len(action.ForwardConfig.TargetGroups) != 1 || len(all) != 1 {
		return "", all, nil
	}
	return all[0], all, nil
}

// backend is one Service port an Ingress sends to, by name or number
type backend struct {
	service, portName string
	port              int64
}

// ingressBackends gives back every backend an Ingress names, its default backend and each path's
func ingressBackends(o *unstructured.Unstructured) []backend {
	var out []backend
	read := func(m map[string]any) {
		name, _, _ := unstructured.NestedString(m, "service", "name")
		if name == "" {
			return
		}
		pn, _, _ := unstructured.NestedString(m, "service", "port", "name")
		num, _, _ := unstructured.NestedInt64(m, "service", "port", "number")
		out = append(out, backend{service: name, portName: pn, port: num})
	}
	if d, ok, _ := unstructured.NestedMap(o.Object, "spec", "defaultBackend"); ok {
		read(d)
	}
	rules, _, _ := unstructured.NestedSlice(o.Object, "spec", "rules")
	for _, rule := range rules {
		rm, _ := rule.(map[string]any)
		paths, _, _ := unstructured.NestedSlice(rm, "http", "paths")
		for _, pa := range paths {
			pm, _ := pa.(map[string]any)
			if b, ok := pm["backend"].(map[string]any); ok {
				read(b)
			}
		}
	}
	return out
}

// nodePortBackends tells if every backend an Ingress names, of none, is a Service the export holds with node ports, NodePort or LoadBalancer, which instance targets reach too
// a ClusterIP backend, or one the export doesn't hold, needs ip targets on the AWS Load Balancer Controller, which refuses it otherwise
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_target_group.go#L206-L210
func (t *translator) nodePortBackends(o *unstructured.Unstructured) bool {
	bs := ingressBackends(o)
	for _, b := range bs {
		svc := t.services[o.GetNamespace()+"/"+b.service]
		if svc == nil {
			return false
		}
		if typ, _, _ := unstructured.NestedString(svc.Object, "spec", "type"); typ != "NodePort" && typ != "LoadBalancer" {
			return false
		}
	}
	// an Ingress naming no backend has no targets to type
	return true
}

// paramsOf takes the controller serving an Ingress, and gives back the name and spec of the IngressClassParams its class loads, nil for none or one the export doesn't hold
func (t *translator) paramsOf(s *capability.IngressServed) (string, map[string]any) {
	if s == nil || s.ClassObject == nil {
		return "", nil
	}
	group, _, _ := unstructured.NestedString(s.ClassObject, "spec", "parameters", "apiGroup")
	name, _, _ := unstructured.NestedString(s.ClassObject, "spec", "parameters", "name")
	params := t.ingressFacts.Params[group+"/"+name]
	if params == nil {
		return "", nil
	}
	spec, _, _ := unstructured.NestedMap(params, "spec")
	return name, spec
}

// paramsAccess takes the controller serving an Ingress, and reads its IngressClassParams field by field, giving back their access controls, a field SetDrift doesn't model counting as one
// ReadParams is in pkg/capability/access.go
func (t *translator) paramsAccess(s *capability.IngressServed) []capability.AccessHit {
	// invoking IngressParams for whether the export shows the params, its defined in pkg/capability/ingress.go
	if _, known, why := t.m.IngressParams(s, t.ingressFacts); !known {
		return []capability.AccessHit{{Key: "IngressClassParams", What: "aren't read: " + why + ", and they may narrow who can connect too"}}
	}
	name, spec := t.paramsOf(s)
	if spec == nil {
		return nil
	}
	return capability.ReadParams(s.Reader, name, spec).Access
}

// backendConfigAccess takes an Ingress and its controller's access keys, and reads those the BackendConfigs its backend Services name turn on, like GKE's Cloud Armor policy or Identity-Aware Proxy
// a Service names them in cloud.google.com/backend-config, or the older beta key, as JSON with a default and a config per port
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/annotations/service.go#L37-L47
func (t *translator) backendConfigAccess(o *unstructured.Unstructured, keys []capability.AccessKey) []capability.AccessHit {
	if !slices.ContainsFunc(keys, func(k capability.AccessKey) bool { return k.BackendConfig != "" }) {
		return nil
	}
	var out []capability.AccessHit
	seen := map[string]bool{}
	for _, b := range ingressBackends(o) {
		svc := t.services[o.GetNamespace()+"/"+b.service]
		// a Service the export doesn't hold may name a BackendConfig, so its asked about
		if svc == nil {
			if !seen["Service "+b.service] {
				seen["Service "+b.service] = true
				out = append(out, capability.AccessHit{Key: "Service " + b.service, What: "isn't in the export, and the BackendConfig it may name may narrow who can connect"})
			}
			continue
		}
		if seen["Service "+b.service] {
			continue
		}
		seen["Service "+b.service] = true
		ann := svc.GetAnnotations()
		v := ann["cloud.google.com/backend-config"]
		if v == "" {
			v = ann["beta.cloud.google.com/backend-config"]
		}
		if v == "" {
			continue
		}
		var cfg struct {
			Default string            `json:"default"`
			Ports   map[string]string `json:"ports"`
		}
		// one that doesn't parse, or names a BackendConfig the export doesn't hold, may turn either on, so its asked about
		if json.Unmarshal([]byte(v), &cfg) != nil {
			out = append(out, capability.AccessHit{Key: "Service " + svc.GetName() + "'s backend-config", What: "doesn't parse as a BackendConfig reference, and the BackendConfig it meant may narrow who can connect"})
			continue
		}
		names := append([]string{cfg.Default}, slices.Sorted(maps.Values(cfg.Ports))...)
		for _, n := range names {
			bc := t.backendConfigs[svc.GetNamespace()+"/"+n]
			if n == "" || seen[n] {
				continue
			}
			seen[n] = true
			if bc == nil {
				out = append(out, capability.AccessHit{Key: "BackendConfig " + n, What: "isn't in the export, and it may narrow who can connect"})
				continue
			}
			for _, k := range keys {
				if k.BackendConfig == "" {
					continue
				}
				val, found, _ := unstructured.NestedFieldNoCopy(bc, append([]string{"spec"}, strings.Split(k.BackendConfig, ".")...)...)
				if !found || val == false || val == "" || val == nil {
					continue
				}
				out = append(out, capability.AccessHit{Key: "BackendConfig " + n + " " + k.BackendConfig, What: k.What})
			}
		}
	}
	return out
}

// invalidRanges gives back the access hit for source ranges that aren't CIDRs
// AKS reads one as denying everything but the valid ranges, the AWS Load Balancer Controller and the other cloud providers refuse the list
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/accesscontrol.go#L219-L227
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_listener.go#L279-L285
func invalidRanges(invalid []string) capability.AccessHit {
	return capability.AccessHit{Key: "source ranges", What: fmt.Sprintf("hold %s, which aren't CIDRs, so the source refused the list or let in only the valid ranges. Only the valid ones are carried over", strings.Join(invalid, ", "))}
}

// ingressHTTPS takes an Ingress's patch, ref, object and the controller serving it on the source, and when it refused or redirected plain HTTP gives back the target's annotations that do the same, and whether its left out
// the source's listeners are read off its annotations, its IngressClassParams and the FrontendConfig it names together, as its controller does
// a target with no key for it asks, leave-out by default, since serving plain HTTP where the source refused it sends cookies and passwords in the clear
// something that may refuse it which SetDrift can't read, like a FrontendConfig the export doesn't hold, asks too, writing the target's HTTPS keys by default
func (t *translator) ingressHTTPS(p *Patch, ref string, o *unstructured.Unstructured, s *capability.IngressServed) (map[string]string, bool) {
	if s == nil || s.Reader == nil {
		return nil, false
	}
	_, params := t.paramsOf(s)
	rd := capability.ReadHTTPS(s.Reader.HTTPS, o.GetAnnotations(), params)
	// invoking frontendHTTPS for what the FrontendConfig it names says, and groupHTTPS for its IngressGroup's redirect, theyre defined below
	if rd.Key == "" {
		rd = t.frontendHTTPS(ref, o, s.Reader.FrontendConfig)
	}
	if rd.Key == "" {
		rd = t.groupHTTPS(o, s)
	}
	// params the export doesn't show may name a certificate or redirect, so the reading is unknown
	if _, known, why := t.m.IngressParams(s, t.ingressFacts); rd.Key == "" && !known {
		rd = capability.HTTPSReading{Key: why + ", and its certificates or redirect may make it HTTPS only", Unknown: true}
	}
	if rd.Key == "" {
		return nil, false
	}
	tgt := t.tgt.Translate.Ingress
	write, how := tgt.HTTPSOnly, "refuses plain HTTP"
	if rd.Redirect && tgt.HTTPSRedirect != nil {
		write, how = tgt.HTTPSRedirect, "redirects plain HTTP to HTTPS"
	}
	feature := "https-only/" + "Ingress/" + qualified(o)
	if write == nil {
		what := fmt.Sprintf("%s refused plain HTTP on %s (%s). SetDrift knows no key that makes %s's Ingress refuse or redirect it. allow-plain serves it over plain HTTP too, so add a redirect yourself first; leave-out leaves it out", ref, t.sourceName(), rd.Key, t.tgt.Name)
		if rd.Unknown {
			what = fmt.Sprintf("%s may refuse plain HTTP on %s: %s. SetDrift knows no key that makes %s's Ingress refuse or redirect it. allow-plain serves it over plain HTTP too, so add a redirect yourself first; leave-out leaves it out", ref, t.sourceName(), rd.Key, t.tgt.Name)
		}
		// no default, leaving it out breaks what it served and allow-plain is less secure than the source, so neither keeps what the source built
		if t.decide(Decision{Feature: feature, What: what, Options: []string{LeaveOut, AllowPlain}, Basis: Fingerprint(o.Object)}) == LeaveOut {
			p.Delete = true
			p.Why = append(p.Why, "left out"+t.decidedHow(feature)+": "+what)
			return nil, true
		}
		return nil, false
	}
	if rd.Unknown {
		what := fmt.Sprintf("%s may refuse plain HTTP on %s: %s. equivalent makes it HTTPS only on %s (%s), the safe reading; allow-plain serves plain HTTP too", ref, t.sourceName(), rd.Key, t.tgt.Name, formatParams(write))
		if t.decide(Decision{Feature: feature, What: what, Options: []string{Equivalent, AllowPlain}, Default: Equivalent, Basis: Fingerprint(o.Object)}) != Equivalent {
			return nil, false
		}
	}
	if rd.Redirect && tgt.HTTPSRedirect == nil {
		how = "refuses plain HTTP, the source redirected it, and " + t.tgt.Name + " has no key for a redirect"
	}
	p.Why = append(p.Why, fmt.Sprintf("HTTPS only (%s on the source), so it %s on %s", rd.Key, how, t.tgt.Name))
	if tgt.HTTPSNeeds != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is HTTPS only on %s: %s", ref, t.tgt.Name, tgt.HTTPSNeeds))
	}
	return write, false
}

// groupHTTPS takes an Ingress and the controller serving it, and tells if another member of its IngressGroup turns on a redirect the whole group shares, or has params the export doesn't show
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_builder.go#L519-L540
func (t *translator) groupHTTPS(o *unstructured.Unstructured, s *capability.IngressServed) capability.HTTPSReading {
	for _, mo := range t.m.IngressGroupMembers(s, o.Object, t.ingressFacts) {
		mu := &unstructured.Unstructured{Object: mo}
		ms := t.m.IngressServedBy(mo, t.from, t.ingressFacts)
		if ms == nil || ms.Reader == nil {
			continue
		}
		var keys []capability.HTTPSKey
		for _, h := range ms.Reader.HTTPS {
			if h.Group {
				keys = append(keys, h)
			}
		}
		_, params := t.paramsOf(ms)
		if rd := capability.ReadHTTPS(keys, mu.GetAnnotations(), params); rd.Key != "" {
			rd.Key = "IngressGroup member " + qualified(mu) + "'s " + rd.Key
			return rd
		}
		if _, known, why := t.m.IngressParams(ms, t.ingressFacts); !known {
			return capability.HTTPSReading{Key: "IngressGroup member " + qualified(mu) + ": " + why + ", and its redirect is the group's", Unknown: true}
		}
	}
	return capability.HTTPSReading{}
}

// frontendHTTPS takes an Ingress's ref and object and the FrontendConfig its controller reads, and tells if the one it names redirects plain HTTP
// one the export doesn't hold, or with a field SetDrift doesn't model, may, so the reading is unknown, its other settings go in a note
func (t *translator) frontendHTTPS(ref string, o *unstructured.Unstructured, fc *capability.FrontendConfig) capability.HTTPSReading {
	if fc == nil {
		return capability.HTTPSReading{}
	}
	name := strings.TrimSpace(o.GetAnnotations()[fc.Annotation])
	if name == "" {
		return capability.HTTPSReading{}
	}
	where := fmt.Sprintf("%s %s", fc.Kind, name)
	cfg := t.frontendConfigs[o.GetNamespace()+"/"+name]
	if cfg == nil {
		return capability.HTTPSReading{Key: fmt.Sprintf("it names %s in %s, which the export doesn't hold, and it can redirect plain HTTP to HTTPS", where, fc.Annotation), Unknown: true}
	}
	spec, _, _ := unstructured.NestedMap(cfg, "spec")
	path := strings.Split(fc.Redirect, ".")
	var unknown []string
	for _, f := range slices.Sorted(maps.Keys(spec)) {
		switch what, ok := fc.Settings[f]; {
		case f == path[0]:
		case ok:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its %s %s %s", ref, where, f, what))
		default:
			unknown = append(unknown, f)
		}
	}
	if on, _, _ := unstructured.NestedBool(spec, path...); on {
		// a field SetDrift doesn't model is still asked about, the redirect is carried over by default
		rd := capability.HTTPSReading{Key: where + " " + fc.Redirect, Redirect: true}
		if len(unknown) > 0 {
			rd.Key, rd.Unknown = fmt.Sprintf("its %s redirects, and sets %s, which SetDrift doesn't model", where, strings.Join(unknown, ", ")), true
		}
		return rd
	}
	if len(unknown) > 0 {
		return capability.HTTPSReading{Key: fmt.Sprintf("its %s sets %s, which SetDrift doesn't model", where, strings.Join(unknown, ", ")), Unknown: true}
	}
	return capability.HTTPSReading{}
}

// ingressBackend takes an Ingress and the controller serving it on the source, and gives back the target's annotations for the backends' protocol and health check path the source set, and the backend Services that speak HTTPS when only some do
// with every backend HTTPS the Ingress says so, with some the Services do, the AWS Load Balancer Controller reads the key off each and the Service's wins
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_target_group.go#L320
func (t *translator) ingressBackend(o *unstructured.Unstructured, s *capability.IngressServed) (map[string]string, []*unstructured.Unstructured) {
	tgt := t.tgt.Translate.Ingress
	if s == nil || s.Reader == nil {
		return nil, nil
	}
	r := s.Reader
	out := map[string]string{}
	if r.HealthCheckPath != "" && tgt.HealthCheckPath != "" {
		if v := o.GetAnnotations()[r.HealthCheckPath]; v != "" {
			out[tgt.HealthCheckPath] = v
		}
	}
	if r.BackendProtocol == nil || tgt.BackendProtocol == "" {
		return out, nil
	}
	if v := o.GetAnnotations()[r.BackendProtocol.Annotation]; r.BackendProtocol.Annotation != "" && strings.EqualFold(v, "https") {
		out[tgt.BackendProtocol] = tgt.HTTPSValue
		return out, nil
	}
	if len(r.BackendProtocol.ServicePorts) == 0 {
		return out, nil
	}
	var https []*unstructured.Unstructured
	all := true
	for _, b := range ingressBackends(o) {
		svc := t.services[o.GetNamespace()+"/"+b.service]
		if svc == nil {
			all = false
			continue
		}
		// invoking portProtocol for what the Service says its port speaks, its defined below
		if portProtocol(svc, b, r.BackendProtocol.ServicePorts) == "HTTPS" {
			if !slices.Contains(https, svc) {
				https = append(https, svc)
			}
		} else {
			all = false
		}
	}
	if len(https) > 0 && all {
		out[tgt.BackendProtocol] = tgt.HTTPSValue
		return out, nil
	}
	return out, https
}

// portProtocol takes a Service, an Ingress backend on it and the annotations holding its ports' protocols by port name, and gives back the protocol of that port, upper case, empty when none is set
// ingress-gce reads the older key first and keys the map by the port's name
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/annotations/service.go#L81-L104
func portProtocol(svc *unstructured.Unstructured, b backend, keys []string) string {
	name := b.portName
	if name == "" {
		ports, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
		for _, it := range ports {
			m, _ := it.(map[string]any)
			if fmt.Sprint(m["port"]) == strconv.FormatInt(b.port, 10) {
				name, _ = m["name"].(string)
			}
		}
	}
	for _, k := range keys {
		v, ok := svc.GetAnnotations()[k]
		if !ok {
			continue
		}
		var byPort map[string]string
		if json.Unmarshal([]byte(v), &byPort) != nil {
			return ""
		}
		return strings.ToUpper(byPort[name])
	}
	return ""
}

// httpsBackends writes the target's backend protocol on the backend Services that speak HTTPS where only some of an Ingress's backends do, once every object is through so their own patches are there
func (t *translator) httpsBackends() {
	tgt := t.tgt.Translate.Ingress
	for _, svc := range t.httpsSvc {
		p := &t.r.Patches[t.patchOf(svc)]
		if p.Delete || opAtPath(p, "/metadata/annotations/"+escape(tgt.BackendProtocol)) {
			continue
		}
		if len(svc.GetAnnotations()) == 0 && !hasAddedAnnotations(p) {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(tgt.BackendProtocol), Value: tgt.HTTPSValue})
		p.Why = append(p.Why, fmt.Sprintf("annotation %s: %s added: its port serves HTTPS on the source, and %s's ALB reads the protocol off the Service", tgt.BackendProtocol, tgt.HTTPSValue, t.tgt.Name))
	}
}

// ingressClassObjects writes the IngressClass and params the target variant's clusters don't come with, like Auto Mode's, once, when an Ingress was moved to its class
// a class of that name in the export, kept on the target, is the user's own and nothing is written
func (t *translator) ingressClassObjects(objs []*unstructured.Unstructured) {
	ic := t.variant
	if ic == nil || ic.IngressClass == nil || !t.ingressMoved {
		return
	}
	name := t.tgt.Translate.Ingress.ClassName
	for _, o := range objs {
		if o.GetKind() != "IngressClass" || o.GetName() != name {
			continue
		}
		if i := t.findPatch(o); i < 0 || !t.r.Patches[i].Delete {
			return
		}
	}
	w := ic.IngressClass
	cls := map[string]any{"controller": w.Controller}
	if w.ParamsKind != "" {
		group, _, _ := strings.Cut(w.ParamsAPIVersion, "/")
		cls["parameters"] = map[string]any{"apiGroup": group, "kind": w.ParamsKind, "name": name}
		t.r.Added = append(t.r.Added, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": w.ParamsAPIVersion, "kind": w.ParamsKind,
			"metadata": map[string]any{"name": name},
			"spec":     maps.Clone(w.Params),
		}})
	}
	t.r.Added = append(t.r.Added, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "IngressClass",
		"metadata": map[string]any{"name": name},
		"spec":     cls,
	}})
	note := fmt.Sprintf("%s %s clusters come with no IngressClass, so the translation adds IngressClass %s (controller %s) and its %s, and the Ingresses moved to it are served. Leave them out if the cluster already has a class %s", t.tgt.Name, variantTitle(t.variant), name, w.Controller, w.ParamsKind, name)
	// with no target profile naming a variant, the platform's default was assumed, which the note says, with how to name another
	if t.profile == nil || t.profile.Target.Variant == "" {
		var others []string
		if tgt := t.m.For(t.to); tgt != nil {
			for _, v := range tgt.Variants {
				if v.Name != t.variant.Name {
					others = append(others, "target.variant: "+v.Name)
				}
			}
		}
		note += fmt.Sprintf(". No target profile names a variant, so %s %s was assumed, %s's default. For another kind of cluster, translate with a target profile naming its variant (%s)", t.tgt.Name, variantTitle(t.variant), t.tgt.Name, strings.Join(others, ", "))
	}
	t.r.Notes = append(t.r.Notes, note)
}

// variantUnsupported takes an Ingress's patch, ref, object and the controller serving it, and in a translation within one cloud to a variant whose own controller reads less than that one, like Auto Mode's, asks when it sets what would be lost
// what's lost is worked out from the two readers, what the source's reads and the variant's, like it, ignores or renames, so no list of its own is kept
// on the target the Ingress keeps its class, which only the source's controller serves, so leave-out is the default
func (t *translator) variantUnsupported(p *Patch, ref string, o *unstructured.Unstructured, s *capability.IngressServed) {
	v := t.variant
	if s == nil || s.Reader == nil || v == nil || v.IngressClass == nil || s.Reader.Controller == v.IngressClass.Controller {
		return
	}
	i := slices.IndexFunc(t.tgt.Translate.Ingress.Controllers, func(r capability.IngressReader) bool { return r.Controller == v.IngressClass.Controller })
	if i < 0 || t.tgt.Translate.Ingress.Controllers[i].Like != s.Reader.Controller {
		return
	}
	own := &t.tgt.Translate.Ingress.Controllers[i]
	_, params := t.paramsOf(s)
	// invoking Lost for what the source's controller reads and the variant's doesn't, its defined in pkg/capability/ingress.go
	hits := own.Lost(s.Reader, o.GetAnnotations(), params)
	// invoking groupLoss for an IngressGroup the variant's controller doesn't read, its defined below
	hits = t.groupLoss(p, o, s, hits)
	if len(hits) == 0 {
		return
	}
	var said []string
	for _, h := range hits {
		said = append(said, h.Key+" "+h.What)
	}
	what := fmt.Sprintf("%s is served by %s on the source and sets what %s %s clusters' own controller (%s) doesn't read: %s. It keeps class %s, which only %s serves, so install that on the target or the settings are lost when you move it to %s's class. accept-unenforced keeps it as it is; leave-out leaves it out", ref, s.Reader.Controller, t.tgt.Name, variantTitle(v), v.IngressClass.Controller, strings.Join(said, "; "), s.Class, s.Reader.Controller, variantTitle(v))
	feature := "ingress-access/" + qualified(o)
	if t.decide(Decision{Feature: feature, What: what, Options: []string{LeaveOut, AcceptUnenforced}, Default: LeaveOut, Basis: Fingerprint(o.Object)}) == LeaveOut {
		p.Delete = true
		p.Why = append(p.Why, "left out"+t.decidedHow(feature)+": "+what)
	}
}

// groupLoss takes an Ingress's patch, the Ingress, the controller serving it on the source and what the variant's controller doesn't read of it, and takes out the key that puts it in its IngressGroup when nothing else of the group is lost with it
// a key is the group's when the Ingress without it is in no group, worked out by the source's reader, so no key is named here
// with the group gone the Ingress gets a load balancer of its own, which keeps all it sets itself, so that's a note
// what another member sets for the whole load balancer, its ranges, WAF or redirect, would no longer cover it, so then it stays a hit and is asked about
// a group spans namespaces, so with an export that may not hold every Ingress a member it doesn't hold may set one, and it stays a hit too
// the group's scheme comes from any member, so when the Ingress alone would get another, the group's is written on it, keeping a public Ingress public, and one that can't be read for certain stays a hit
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer_addons.go#L36-L80
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L83-L102 and #L232-L284, the members of a group are listed across every namespace
func (t *translator) groupLoss(p *Patch, o *unstructured.Unstructured, s *capability.IngressServed, hits []capability.AccessHit) []capability.AccessHit {
	group := t.m.IngressGroupOf(s, o.Object, t.ingressFacts)
	if group == "" {
		return hits
	}
	var out []capability.AccessHit
	for _, h := range hits {
		ann := o.GetAnnotations()
		if _, ok := ann[h.Key]; !ok {
			out = append(out, h)
			continue
		}
		without := o.DeepCopy()
		ann = without.GetAnnotations()
		delete(ann, h.Key)
		without.SetAnnotations(ann)
		if t.m.IngressGroupOf(s, without.Object, t.ingressFacts) == group {
			out = append(out, h)
			continue
		}
		if !t.ingressesKnown {
			h.What += ", so it leaves IngressGroup " + group + ", and the export may not hold every Ingress, so a member in a namespace it left out may set what covers it too, like a WAF or source ranges"
			out = append(out, h)
			continue
		}
		// invoking groupShared for what the other members set for the whole group, its defined below
		if by := t.groupShared(o, s); by != "" {
			h.What += ", so it leaves IngressGroup " + group + ", where " + by + " covers it too"
			out = append(out, h)
			continue
		}
		// invoking ReadIngressExposure for the group's scheme and the one the Ingress gets alone, its defined in pkg/capability/ingress.go
		grp := t.m.ReadIngressExposure(s, o.Object, t.ingressFacts)
		alone := t.m.ReadIngressExposure(s, without.Object, t.ingressFacts)
		if grp.Exposure == "" {
			h.What += ", so it leaves IngressGroup " + group + ", whose scheme can't be read for certain"
			out = append(out, h)
			continue
		}
		scheme := ""
		if alone.Exposure != grp.Exposure {
			want := t.tgt.Translate.Ingress.Internal
			if grp.Exposure == External {
				want = t.tgt.Translate.Ingress.External
			}
			for _, k := range slices.Sorted(maps.Keys(want)) {
				p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: want[k]})
			}
			scheme = fmt.Sprintf(". The group's scheme is %s (%s), so that's written on it, which it would lose alone", grp.Exposure, grp.By)
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s leaves IngressGroup %s on %s %s, whose controller doesn't read %s, so it gets a load balancer of its own. No other member sets anything for the whole group, so who can connect stays the same%s", qualified(o), group, t.tgt.Name, variantTitle(t.variant), h.Key, scheme))
	}
	return out
}

// groupShared takes an Ingress and the controller serving it, and gives back what another member of its IngressGroup sets for the whole load balancer, empty for nothing
func (t *translator) groupShared(o *unstructured.Unstructured, s *capability.IngressServed) string {
	for _, mo := range t.m.IngressGroupMembers(s, o.Object, t.ingressFacts) {
		mu := &unstructured.Unstructured{Object: mo}
		ms := t.m.IngressServedBy(mo, t.from, t.ingressFacts)
		if ms == nil || ms.Reader == nil {
			continue
		}
		ma := t.memberAccess(mu, ms, true)
		if len(ma.blocked) > 0 {
			return "member " + qualified(mu) + "'s " + ma.blocked[0].Key
		}
		if len(ma.ranges) > 0 {
			return "member " + qualified(mu) + "'s source ranges"
		}
	}
	if rd := t.groupHTTPS(o, s); rd.Key != "" {
		return rd.Key
	}
	return ""
}

// frontendConfigKind tells if a group and kind are the FrontendConfig some platform's Ingress controller reads
func (t *translator) frontendConfigKind(group, kind string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool {
		return slices.ContainsFunc(pl.Translate.Ingress.Controllers, func(r capability.IngressReader) bool {
			return r.FrontendConfig != nil && r.FrontendConfig.Group == group && r.FrontendConfig.Kind == kind
		})
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
