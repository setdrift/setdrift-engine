// reads each Service's, Ingress's and Gateway's exposure on the target as written, after every patch, the target profile's included, and asks before any comes out more public than the source
// the target's own readers read the written object, so a public value from the profile's objects or classes, or from SetDrift's own tables, is caught by one path, with no list of cases

package translate

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// AcceptPublic makes a Service, Ingress or Gateway public on the target though the source wasn't, chosen only by hand
const AcceptPublic = "accept-public"

// ExposureOverrideFeature is the decision's prefix, followed by Kind/namespace/name
const ExposureOverrideFeature = "exposure-override/"

// the exposures a written object can have besides internal and external, none for no load balancer at all, unknown for a source class SetDrift can't read
const (
	exposureNone    = "none"
	exposureUnknown = "unknown"
)

// writtenObj is one Service, Ingress or Gateway as the overlay writes it, the source object, the index of its patch, -1 while it has none, and the result
type writtenObj struct {
	o   *unstructured.Unstructured
	i   int
	out map[string]any
}

// patch gives back the object's patch, adding one when it has none yet
func (t *translator) patch(w *writtenObj) *Patch {
	if w.i < 0 {
		w.i = t.patchOf(w.o)
	}
	return &t.r.Patches[w.i]
}

// exposureOverrides reads every Service, Ingress and Gateway the overlay writes on the target and compares it with the source's exposure
// a value the target can't read as an exposure stops the translation, and one more public than the source is a decision with no default
func (t *translator) exposureOverrides(objs []*unstructured.Unstructured) {
	var ws []*writtenObj
	raw := make([]map[string]any, 0, len(objs)+len(t.r.Added))
	for _, o := range objs {
		// only the objects an exposure is read from are rendered, a Service, an Ingress, a Gateway and what an Ingress's controller reads
		read := isService(o) || isIngress(o) || isGateway(o)
		// or any other object holding load balancer keys, which a controller may copy onto a Service it makes
		keyed := !read && t.keyed(o.Object)
		if !read && !keyed && !ingressFact(o) {
			continue
		}
		// invoking findPatch for the object's patch without adding one, an object with none is written as it is, its defined in translate.go
		i := t.findPatch(o)
		var ops []Op
		if i >= 0 {
			if t.r.Patches[i].Delete {
				continue
			}
			ops = t.r.Patches[i].Ops
		}
		// invoking render for the object as the target gets it, its defined below
		out, err := render(o.Object, ops)
		switch {
		// an object whose exposure can't be read is never taken as safe
		case err != nil && (read || keyed):
			t.stop("%s: its patch can't be applied to read its exposure on %s: %s", refOf(o), t.tgt.Name, redact.Scrub(err))
			continue
		case err != nil:
			continue
		}
		raw = append(raw, out)
		if read || keyed {
			ws = append(ws, &writtenObj{o: o, i: i, out: out})
		}
	}
	for _, a := range t.r.Added {
		raw = append(raw, a.Object)
	}
	// the facts an Ingress's controller reads on the target are those of the overlay as written
	facts := capability.NewIngressFacts(raw)
	// within one cloud the source's controller is the one the target runs
	if t.from == t.to {
		facts.LBCScheme = t.ingressFacts.LBCScheme
	}
	// the class the translation writes comes with the target's own controller where the variant needs none written, the map's and never the profile's, which may set a scheme
	if t.variant == nil || t.variant.IngressClass == nil {
		facts.Brought = t.m.For(t.to).Translate.Ingress.ClassName
	}
	// the source's objects are read by the same facts within one cloud, the class its own controller comes with too, so one assumption reads the source, what it builds as it is and the target alike
	// across clouds the source's own facts stand, its controller isn't the target's
	srcFacts := t.ingressFacts
	if t.from == t.to && t.ingressFacts != nil {
		c := *t.ingressFacts
		c.Brought = facts.Brought
		srcFacts = &c
	}
	for _, w := range ws {
		t.overrideOne(w, facts, srcFacts)
	}
}

// overrideOne reads one written object's exposure on the target and what the source proves of it, and acts by the proof alone
// provably internal, or no load balancer, is written with the target's internal setting, provably public is kept public, and unknown is a decision when the target would build it public
// srcFacts are the facts the source's objects are read by
func (t *translator) overrideOne(w *writtenObj, facts, srcFacts *capability.IngressFacts) {
	ref := refOf(w.o)
	// invoking foreignGateway for a Gateway kept on another platform's class, its defined below
	if isGateway(w.o) && t.foreignGateway(w) {
		return
	}
	// invoking copiedKeys for a Gateway of a class no platform has, or an object that isn't a Service, Ingress or Gateway, theyre defined in exposuregenerated.go
	if !isService(w.o) && !isIngress(w.o) && (!isGateway(w.o) || t.selfManaged(w)) {
		t.copiedKeys(w)
		return
	}
	if t.backstopOff {
		return
	}
	// invoking sourceProof, the one reading of the source's exposure, its defined below
	src, srcBy := t.sourceProof(w.o, srcFacts)
	got, by, bad := t.writtenExposure(w.o, w.out, facts)
	pending := t.pending[w.o.GetKind()+"/"+qualified(w.o)]
	// a value the target can't read stops it whatever the source's exposure reads, undecided or not
	// only the source's own values, while the decision it raised holds the translation, wait for that answer, which rewrites them, so the stop doesn't hide the decision
	// so then its read again with only the annotations the translation added or changed, and any of those the target can't read still stops it
	if bad != "" && pending {
		_, _, bad = t.writtenExposure(w.o, changedAnnotations(w.out, w.o.GetAnnotations()), facts)
	}
	// a load balancer type the translation or the target profile wrote that the target's controllers don't take hands it to another of them, like the legacy AWS provider's public Classic Load Balancer for External
	// one carried as the source had it builds there as it did, which the source's own reading already went by
	if bad == "" && isService(w.o) {
		lb := t.tgt.Translate.LoadBalancer
		// invoking TypeOf, its defined in pkg/capability/readers.go
		changed := (&unstructured.Unstructured{Object: changedAnnotations(w.out, w.o.GetAnnotations())}).GetAnnotations()
		if typ, v, set := lb.TypeOf(changed); set && typ == nil {
			bad = unreadableType(lb.Types, v, t.tgt.Name)
		}
	}
	if bad != "" {
		t.stop("%s: %s", ref, bad)
		return
	}
	safe := got == Internal || got == exposureNone
	feature := ExposureOverrideFeature + w.o.GetKind() + "/" + qualified(w.o)
	switch src {
	// public on the source, so public is kept
	case External:
		return
	// never public from internal, so the target's internal setting is written, with nothing to decide
	case Internal, exposureNone:
		if safe {
			return
		}
		why := fmt.Sprintf("%s on the source (%s), so it's never made public", map[string]string{Internal: "internal", exposureNone: "not a load balancer"}[src], srcBy)
		// nothing is asked, only a person's accept-public for this one object in translate-decisions.yaml keeps it public, never a profile setting or mode
		if t.decided(feature) == AcceptPublic {
			what := fmt.Sprintf("%s is %s, but as written it may build public on %s: %s. You chose accept-public for it in %s, so it's kept as written; keep-source writes %s's internal setting", ref, why, t.tgt.Name, by, DecisionsFile, t.tgt.Name)
			if t.decide(Decision{Feature: feature, What: what, Options: []string{KeepSource, AcceptPublic}, Default: KeepSource, Basis: Fingerprint([]any{w.o.Object, w.out})}) == AcceptPublic {
				p := t.patch(w)
				p.Why = append(p.Why, "public on "+t.tgt.Name+", as decided for this object, though it's "+why)
				return
			}
		}
		t.keepInternal(w, ref, facts, why, "")
		return
	}
	// unknown on the source, its own decision or stop holds the translation when the object raised one, and its answer rewrites the exposure
	if pending || safe {
		return
	}
	// checking if its within one cloud and the target reads the written object as it reads the source's, with the export's own facts, if so nothing the translation wrote changed what it builds
	// like a GKE Ingress whose add-on the export can't show, which the cluster's own controller builds as it did
	// an exposure neither side reads counts only for an object the translation left exactly as it was, or one whose exposure settings are the source's own, its type, class and every annotation the target reads them from, while the profile changes nothing else its controller reads, like a label set on it
	if base, _, _ := t.writtenExposure(w.o, w.o.Object, srcFacts); t.from == t.to && (got == base && (got != "" || reflect.DeepEqual(w.out, jsonValue(w.o.Object))) || len(t.sourceSettings(w.o, w.out)) == 0 && !t.profileSetsFacts(w.o)) {
		return
	}
	if got == "" {
		by = "an exposure " + t.tgt.Name + "'s rules can't read for certain (" + by + "), which may be public"
	}
	cause := "The target profile's objects or classes, or a value SetDrift wrote, did this"
	if !t.profileSets(w.o) {
		cause = "The target profile sets nothing it's read from, so a value SetDrift wrote or an object of the export did this"
	}
	what := fmt.Sprintf("%s isn't proven internal or public on the source: %s, and only what %s's own controllers read counts. As written it may build public on %s: %s. %s", ref, srcBy, t.sourceName(), t.tgt.Name, by, cause)
	// within one cloud keep-source writes back the source's own settings, which may be public, so its no secure default and the translation holds for the answer
	asIs := t.from == t.to
	def := KeepSource
	if asIs {
		def = ""
		what += ". The translation holds until you choose. keep-source writes back the source's own exposure settings, so it builds as it does on the source; accept-public keeps it as written, public. Choose one for " + feature + " in " + DecisionsFile
	} else {
		what += fmt.Sprintf(". It's written with %s's internal setting by default (keep-source), or left out where that can't be read as internal. To make it internet-facing, choose accept-public for %s in %s, only if it should be reachable from the internet", t.tgt.Name, feature, DecisionsFile)
	}
	switch t.decide(Decision{Feature: feature, What: what, Options: []string{KeepSource, AcceptPublic}, Default: def, Basis: Fingerprint([]any{w.o.Object, w.out})}) {
	case KeepSource:
		if asIs {
			t.keepAsSource(w, ref, facts, srcFacts)
			return
		}
		t.keepInternal(w, ref, facts, "its exposure on the source isn't proven"+t.decidedHow(feature), feature)
	case AcceptPublic:
		p := t.patch(w)
		p.Why = append(p.Why, "public on "+t.tgt.Name+", as decided, though the source didn't prove it public")
	}
}

// keepInternal writes the target's internal setting on a written object kept off the internet, and leaves it out or stops if it still reads public
// why says why it's kept internal, for its Why, and feature is the decision that chose it, empty when the source proved it internal and nothing was asked
func (t *translator) keepInternal(w *writtenObj, ref string, facts *capability.IngressFacts, why, feature string) {
	p := t.patch(w)
	// lead says what kept it internal, for a stop
	lead := "keep-source was chosen"
	if feature == "" {
		lead = "it's " + why
	}
	switch {
	case isService(w.o):
		lb := t.tgt.Translate.LoadBalancer
		ann, _, _ := unstructured.NestedStringMap(w.out, "metadata", "annotations")
		if _, ok, _ := unstructured.NestedMap(w.out, "metadata", "annotations"); !ok {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		cls, _, _ := unstructured.NestedString(w.o.Object, "spec", "loadBalancerClass")
		// invoking exposureAnnotations for what writes internal on the target, with its cloud provider's own key for a Service naming no class, its defined in translate.go
		internal := t.exposureAnnotations(Internal, classAfter(p, cls))
		for _, k := range lb.ExposureKeys() {
			if _, carried := ann[k.Annotation]; carried {
				if _, writes := internal[k.Annotation]; !writes {
					p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k.Annotation)})
				}
			}
		}
		for _, k := range sortedKeys(internal) {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: internal[k]})
		}
		// invoking matchClass so a class the written object keeps can't build it public, its defined in translate.go
		t.matchClass(p, cls, Internal, internal)
	case isGateway(w.o):
		// the target's own internal class, else it's left out, nothing else keeps a Gateway off the internet
		gw := t.m.For(t.to).Translate.Gateway
		if gw == nil || gw.InternalClass == "" {
			p.Delete = true
			p.Why = append(p.Why, "left out, "+why+": "+t.tgt.Name+" has no internal Gateway class SetDrift knows, so it stays off the internet")
			return
		}
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/gatewayClassName", Value: gw.InternalClass})
	default:
		// the target's own internal setting, never the profile's, which may be what made it public
		in := t.m.For(t.to).Translate.Ingress
		// an Ingress with no annotations gets the map its internal setting goes in
		if _, ok, _ := unstructured.NestedMap(w.out, "metadata", "annotations"); !ok && (in.ClassAnnotation || len(in.Internal) > 0) {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		switch {
		case in.ClassAnnotation && in.InternalClass != "":
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(ingressClassAnnotation), Value: in.InternalClass})
			// the API server refuses an Ingress with both the class annotation and spec.ingressClassName, so the field goes
			if _, named, _ := unstructured.NestedString(w.out, "spec", "ingressClassName"); named {
				p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/ingressClassName"})
			}
		case !in.ClassAnnotation && len(in.Internal) > 0 && !in.InternalUnsupported:
			for _, k := range sortedKeys(in.Internal) {
				p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: in.Internal[k]})
			}
		default:
			// the target offers no internal Ingress of its own, so keeping it off the internet means leaving it out
			p.Delete = true
			p.Why = append(p.Why, "left out, "+why+": "+t.tgt.Name+"'s own controller offers no internal Ingress, so it stays off the internet")
			return
		}
	}
	// the facts are read again with the object as now written, an IngressClass or its params among them, a patch that can't be applied reads as not known
	got, by, bad := "", "", ""
	if out, err := render(w.o.Object, p.Ops); err != nil {
		by = "its patch can't be applied: " + redact.Scrub(err)
	} else {
		got, by, bad = t.writtenExposure(w.o, out, facts)
	}
	if bad == "" && (got == Internal || got == exposureNone) {
		p.Why = append(p.Why, "kept internal on "+t.tgt.Name+", "+why+", with its internal setting written")
		// invoking refusedNote for a source proven internal, a setting of the target profile's is refused, never asked about, its defined below
		t.refusedNote(w.o, ref, why, feature, "kept internal")
		return
	}
	// checking if the target profile sets nothing it's read from, if so nothing the person can take out keeps it public, and its left out so it stays off the internet
	// a source proven internal is left out too, a profile setting never makes it public and isn't asked about, only a person's accept-public for it does
	if !t.profileSets(w.o) || feature == "" {
		still := "it still reads public on " + t.tgt.Name
		if bad == "" && got == "" {
			still = "SetDrift can't read for certain that " + t.tgt.Name + " builds it internal (" + by + ")"
		}
		p.Delete = true
		p.Why = append(p.Why, fmt.Sprintf("left out, %s: even with %s's internal setting written %s, so it stays off the internet", why, t.tgt.Name, still))
		t.refusedNote(w.o, ref, why, feature, "left out")
		return
	}
	// checking if it can't be read for certain, rather than read public, if so the stop says what's missing, like an IngressClass the export doesn't hold
	if bad == "" && got == "" {
		t.stop("%s: %s, but even with %s's internal setting written SetDrift can't read for certain that %s builds it internal (%s). Add what it reads to the export, like its IngressClass, or take the setting out of the target profile", ref, lead, t.tgt.Name, t.tgt.Name, by)
		return
	}
	t.stop("%s: %s, but its target profile settings keep it public on %s even with %s's internal setting written. Take the setting that makes it public out of the target profile", ref, lead, t.tgt.Name, t.tgt.Name)
}

// refusedNote takes an object a source proved internal and kept off the internet, and names in a note the target profile's settings that reach its exposure, refused, with how to make it public for this one object
// a decision's keep-source, feature set, says nothing, the person chose it
func (t *translator) refusedNote(o *unstructured.Unstructured, ref, why, feature, done string) {
	if feature != "" {
		return
	}
	// invoking profileExposureSettings, its defined below
	set := t.profileExposureSettings(o)
	if len(set) == 0 {
		return
	}
	f := ExposureOverrideFeature + o.GetKind() + "/" + qualified(o)
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s on %s, as written it may have built public, and the target profile's %s refused for it, since it's %s. Nothing was asked. To make it public anyway, choose %s for %s in %s", ref, done, t.tgt.Name, strings.Join(set, ", ")+map[bool]string{true: " was", false: " were"}[len(set) == 1], why, AcceptPublic, f, DecisionsFile))
}

// profileExposureSettings names the target profile's settings that reach an object's exposure on the target, its kind of cluster, its load balancer class for a Service, its Ingress classes and Ingress objects for an Ingress, and the object's own entry
func (t *translator) profileExposureSettings(o *unstructured.Unstructured) []string {
	p := t.profile
	if p == nil {
		return nil
	}
	var out []string
	if p.Target.Variant != "" {
		out = append(out, "target.variant "+p.Target.Variant)
	}
	if isService(o) && p.Target.LoadBalancerClass != "" {
		out = append(out, "target.loadBalancerClass "+p.Target.LoadBalancerClass)
	}
	if in := p.Target.Ingress; isIngress(o) && in != nil {
		for _, c := range [][2]string{{"className", in.ClassName}, {"internalClass", in.InternalClass}, {"externalClass", in.ExternalClass}} {
			if c[1] != "" {
				out = append(out, "target.ingress."+c[0]+" "+c[1])
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(p.Objects)) {
		kind, _, _ := strings.Cut(k, "/")
		if k == objectKey(o) || isIngress(o) && (kind == "IngressClass" || kind == "IngressClassParams" || kind == "NginxIngressController") {
			out = append(out, "objects."+k)
		}
	}
	return out
}

// keepAsSource writes back the source's own exposure settings on a written object whose exposure on the source can't be read, within one cloud, so the target builds it as the source does, and stops if the target profile still makes it build otherwise
// its class and every annotation the target reads its exposure or its controller's settings from go back to the source's, nothing else of the translation's is undone
func (t *translator) keepAsSource(w *writtenObj, ref string, facts, srcFacts *capability.IngressFacts) {
	p := t.patch(w)
	p.Ops = append(p.Ops, t.sourceSettings(w.o, w.out)...)
	// read again as now written, and against the source as it is, by the same facts as everywhere else
	got, by, bad := "", "", ""
	if out, err := render(w.o.Object, p.Ops); err != nil {
		by = "its patch can't be applied: " + redact.Scrub(err)
	} else {
		w.out = out
		got, by, bad = t.writtenExposure(w.o, out, facts)
	}
	base, _, _ := t.writtenExposure(w.o, w.o.Object, srcFacts)
	// with the source's settings, read by the same facts, it builds what it built, so long as the target profile changes nothing else it's read from
	if bad == "" && (got == base && got != "" || len(t.sourceSettings(w.o, w.out)) == 0 && !t.profileSetsFacts(w.o)) {
		p.Why = append(p.Why, "kept with the source's own exposure settings on "+t.tgt.Name+", as decided, so it builds as it does on the source")
		return
	}
	t.stop("%s: keep-source was chosen, but even with the source's own exposure settings written back, the target profile's settings may make %s build it otherwise than the source (%s). Take the setting out of the target profile", ref, t.tgt.Name, by)
}

// sourceSettings gives back the patch ops that bring a written object's exposure settings back to the source object's, none when they're the same
// the settings are its type and class, and every annotation the target reads its exposure or its Ingress controller's settings from, a Gateway's infrastructure annotations among them
func (t *translator) sourceSettings(src *unstructured.Unstructured, written map[string]any) []Op {
	out, _ := jsonValue(written).(map[string]any)
	if out == nil {
		return nil
	}
	var ops []Op
	apply := func(op Op) {
		if applyPatchOp(out, op) == nil {
			ops = append(ops, op)
		}
	}
	var fields [][]string
	switch {
	case isService(src):
		fields = [][]string{{"spec", "type"}, {"spec", "loadBalancerClass"}}
	case isIngress(src):
		fields = [][]string{{"spec", "ingressClassName"}}
	case isGateway(src):
		fields = [][]string{{"spec", "gatewayClassName"}, {"spec", "infrastructure", "annotations"}}
	}
	for _, f := range fields {
		was, had, _ := unstructured.NestedFieldNoCopy(src.Object, f...)
		now, has, _ := unstructured.NestedFieldNoCopy(out, f...)
		switch {
		case had && (!has || !reflect.DeepEqual(jsonValue(was), jsonValue(now))):
			// every map on the way is made, a patch adds only into one that's there
			for n := 1; n < len(f); n++ {
				if at(out, f[:n]) == nil {
					apply(Op{Op: "add", Path: pathOf(f[:n]), Value: map[string]any{}})
				}
			}
			apply(Op{Op: "add", Path: pathOf(f), Value: jsonValue(was)})
		case !had && has:
			apply(Op{Op: "remove", Path: pathOf(f)})
		}
	}
	was := src.GetAnnotations()
	now := (&unstructured.Unstructured{Object: out}).GetAnnotations()
	reads := func(k string) bool {
		return t.m.ReadsExposure(k) || k == ingressClassAnnotation || isIngress(src) && slices.Contains(t.m.IngressAnnotationOwners(k), t.to)
	}
	for _, k := range slices.Sorted(maps.Keys(now)) {
		if _, kept := was[k]; !kept && reads(k) {
			apply(Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(was)) {
		if v, ok := now[k]; reads(k) && (!ok || v != was[k]) {
			if _, ok, _ := unstructured.NestedMap(out, "metadata", "annotations"); !ok {
				apply(Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
			}
			apply(Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: was[k]})
		}
	}
	return ops
}

// profileSetsFacts tells if the target profile sets anything an Ingress's controller reads besides the Ingress itself, the profile's ingress classes, an IngressClass, its params, an NginxIngressController, or another Ingress, which may share its load balancer
func (t *translator) profileSetsFacts(o *unstructured.Unstructured) bool {
	p := t.profile
	if p == nil || !isIngress(o) {
		return false
	}
	if p.Target.Ingress != nil {
		return true
	}
	for k := range p.Objects {
		if kind, _, _ := strings.Cut(k, "/"); kind == "IngressClass" || kind == "IngressClassParams" || kind == "NginxIngressController" || kind == "Ingress" && k != objectKey(o) {
			return true
		}
	}
	return false
}

// pathOf writes a path of keys as a JSON patch path
func pathOf(path []string) string {
	var b strings.Builder
	for _, s := range path {
		b.WriteString("/" + escape(s))
	}
	return b.String()
}

// profileSets tells if the target profile sets anything an object's exposure on the target is read from, an objects entry for it, and for an Ingress the profile's ingress classes or an IngressClass, its params or an NginxIngressController
func (t *translator) profileSets(o *unstructured.Unstructured) bool {
	p := t.profile
	if p == nil {
		return false
	}
	if _, ok := p.Objects[objectKey(o)]; ok {
		return true
	}
	if !isIngress(o) {
		return false
	}
	if p.Target.Ingress != nil {
		return true
	}
	for k := range p.Objects {
		if kind, _, _ := strings.Cut(k, "/"); kind == "IngressClass" || kind == "IngressClassParams" || kind == "NginxIngressController" {
			return true
		}
	}
	return false
}

// changedAnnotations gives back a copy of a written object with only the annotations whose value isn't the source's, added or changed
func changedAnnotations(out map[string]any, was map[string]string) map[string]any {
	c, _ := jsonValue(out).(map[string]any)
	u := &unstructured.Unstructured{Object: c}
	kept := map[string]string{}
	for k, v := range u.GetAnnotations() {
		if w, ok := was[k]; !ok || w != v {
			kept[k] = v
		}
	}
	u.SetAnnotations(kept)
	return c
}

// knownGatewayClass tells if a Gateway class is one of any platform's SetDrift knows
func (t *translator) knownGatewayClass(cls string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return t.m.GatewayExposure(cls, pl.Distribution) != "" })
}

// foreignGateway takes a written Gateway that keeps the source's class, one of another platform's that the target doesn't have, and moves it to the target's class for the same exposure, telling if it did either that or held it
// a class the target has none for is a decision with no default, never carried silently, it would build nothing there, and a class no platform SetDrift knows comes over as it is
// it reads the Gateway as written, so a class the target profile sets goes to the override check instead
func (t *translator) foreignGateway(w *writtenObj) bool {
	cls, _, _ := unstructured.NestedString(w.out, "spec", "gatewayClassName")
	if was, _, _ := unstructured.NestedString(w.o.Object, "spec", "gatewayClassName"); cls != was || t.m.GatewayExposure(cls, t.to) != "" || !t.knownGatewayClass(cls) {
		return false
	}
	// the platform whose class it is, the source's first
	i := slices.IndexFunc(t.m.Platforms, func(pl capability.Platform) bool {
		return pl.Distribution == t.from && t.m.GatewayExposure(cls, pl.Distribution) != ""
	})
	if i < 0 {
		i = slices.IndexFunc(t.m.Platforms, func(pl capability.Platform) bool { return t.m.GatewayExposure(cls, pl.Distribution) != "" })
	}
	x, owner := t.m.GatewayExposure(cls, t.m.Platforms[i].Distribution), t.m.Platforms[i].Name
	p := t.patch(w)
	if gw := t.tgt.Translate.Gateway; x == Internal && gw != nil && gw.InternalClass != "" {
		p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/gatewayClassName", Value: gw.InternalClass})
		p.Why = append(p.Why, fmt.Sprintf("Gateway class %s becomes %s, %s's internal class", cls, gw.InternalClass, t.tgt.Name))
		return true
	}
	ref := refOf(w.o)
	what := fmt.Sprintf("%s names %s's Gateway class %s, which builds it %s, and %s has no %s Gateway class SetDrift knows, so the class would build nothing there. keep-source leaves it on the source cluster and out of the translation; leave-out leaves it out. Either way give it a Gateway class of %s's yourself, in the target profile, if it should run there", ref, owner, cls, x, t.tgt.Name, x, t.tgt.Name)
	switch t.decide(Decision{Feature: "object/" + w.o.GetKind() + "/" + qualified(w.o), What: what, Options: []string{KeepSource, LeaveOut}, Basis: Fingerprint(w.o.Object)}) {
	case KeepSource, LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out of the translation, as decided: "+what)
	}
	return true
}

// ingressClassAnnotation is the annotation every Ingress controller reads its class from before spec.ingressClassName
const ingressClassAnnotation = "kubernetes.io/ingress.class"

// writtenExposure reads a written Service's, Ingress's or Gateway's exposure on the target by the target's own rules, none for a Service with no load balancer, src being the source object
// a class or controller that isn't the target's own is read as unknown, so it asks, unless the source had the same
// bad says why a value it carries can't be read as an exposure at all, naming the value and the spellings the target reads
func (t *translator) writtenExposure(src *unstructured.Unstructured, out map[string]any, facts *capability.IngressFacts) (exposure, by, bad string) {
	u := &unstructured.Unstructured{Object: out}
	ann := u.GetAnnotations()
	switch {
	case isService(u):
		return t.writtenService(src, out, ann)
	case isGateway(u):
		cls, _, _ := unstructured.NestedString(out, "spec", "gatewayClassName")
		// invoking GatewayExposure, the reader of each class's exposure, its defined in pkg/capability/readers.go
		if x := t.m.GatewayExposure(cls, t.to); x != "" {
			return x, "Gateway class " + cls + ", which " + t.tgt.Name + " builds " + x, ""
		}
		return "", "Gateway class " + cls + ", which isn't one of " + t.tgt.Name + "'s that SetDrift knows", ""
	}
	in := t.tgt.Translate.Ingress
	// checking if the target reads its class from the annotation and the translation leaves the Ingress naming one by spec.ingressClassName too, if so the API server refuses it
	if v, has := ann[ingressClassAnnotation]; has && in.ClassAnnotation {
		n, named, _ := unstructured.NestedString(out, "spec", "ingressClassName")
		wasV, hadV := src.GetAnnotations()[ingressClassAnnotation]
		wasN, hadN, _ := unstructured.NestedString(src.Object, "spec", "ingressClassName")
		if named && !(hadV && hadN && wasV == v && wasN == n) {
			return "", "", fmt.Sprintf("it has both %s: %s and spec.ingressClassName: %s, which the API server refuses. Set only the annotation, %s reads its class from it", ingressClassAnnotation, strconv.Quote(shellmd.Comment(v)), strconv.Quote(shellmd.Comment(n)), t.tgt.Name)
		}
	}
	// checking if the target reads an exposure annotation with known values, if so a value it doesn't know is refused
	if k := in.ExposureAnnotation; k != "" {
		var accepted []string
		for _, m := range []map[string]string{in.Internal, in.External} {
			if v, ok := m[k]; ok {
				accepted = append(accepted, v)
			}
		}
		if v, has := ann[k]; has && len(accepted) > 0 && !slices.Contains(accepted, v) {
			return "", "", unreadableExposure(k, v, accepted, t.tgt.Name)
		}
	}
	// invoking IngressServedBy and ReadIngressExposure, the readers every Ingress's exposure goes by, theyre defined in pkg/capability/ingress.go
	// a cloud add-on is taken as on, the target's controller is the one the translation writes for
	s := t.m.IngressServedBy(out, t.to, facts)
	// checking if none of the target's controllers serves it, if so its class is one SetDrift can't read there, and only the source's own class, come over as it is, builds what it built
	if s == nil || s.Platform != t.to {
		if ingressClassOf(out, facts) == ingressClassOf(src.Object, t.ingressFacts) {
			// invoking unshownPublic for a public setting of the target's own written on an Ingress whose class the export can't show, its defined below
			if by, public := t.unshownPublic(out, facts); public {
				return "", by, ""
			}
			// invoking unshownMarked for an exposure key of any cloud's Ingress controller on one whose class the export can't show, its defined below
			if by, marked := t.unshownMarked(src.Object, out, facts); marked {
				return "", by, ""
			}
			return Internal, "served by none of " + t.tgt.Name + "'s controllers, the source's own class", ""
		}
		return "", "class " + ingressClassOf(out, facts) + ", which none of " + t.tgt.Name + "'s controllers SetDrift knows serves", ""
	}
	rd := t.m.ReadIngressExposure(s, out, facts)
	if rd.Exposure == "" {
		return "", strings.Join(append([]string{rd.By}, rd.Why...), ". "), ""
	}
	return rd.Exposure, rd.By, ""
}

// writtenService reads a written Service's exposure on the target, by every controller there that may serve it
func (t *translator) writtenService(src *unstructured.Unstructured, out map[string]any, ann map[string]string) (exposure, by, bad string) {
	typ, _, _ := unstructured.NestedString(out, "spec", "type")
	cls, _, _ := unstructured.NestedString(out, "spec", "loadBalancerClass")
	if typ != "LoadBalancer" && cls == "" {
		return exposureNone, "", ""
	}
	lb := t.tgt.Translate.LoadBalancer
	// checking if it names a class none of the target's controllers serves, if so its the source's own class come over as it is, which builds nothing new, or one SetDrift can't read there
	if _, own := lb.ClassDefaults[cls]; cls != "" && !own {
		if was, _, _ := unstructured.NestedString(src.Object, "spec", "loadBalancerClass"); was == cls {
			return exposureNone, "", ""
		}
		return "", "class " + cls + ", which isn't one of " + t.tgt.Name + "'s own", ""
	}
	// invoking UnknownValue for an exposure key whose value the target doesn't read, its defined in pkg/capability/readers.go
	if k, v, accepted, ok := lb.UnknownValue(ann); ok {
		return "", "", unreadableExposure(k, v, accepted, t.tgt.Name)
	}
	// another cloud's exposure keys go, the target's controller never reads them, so one saying internal can't make it look internal
	own := map[string]string{}
	for k, v := range ann {
		if lb.IsExposureKey(k) || !slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) }) {
			own[k] = v
		}
	}
	// invoking WrittenExposure, which reads it by every controller of the target's that may serve it, the target's components not known, its defined in pkg/capability/readers.go
	x, by := t.m.WrittenExposure(cls, own, t.to)
	return x, by, ""
}

// unshownPublic tells if a written Ingress, which none of the target's controllers serves by what the export shows, carries a public setting of the target's own controller, saying why
// its class may still be one of the target's that the export doesn't hold, a default IngressClass for one naming no class, else one of that name, which would build it public, so it isn't read internal
// only an IngressClass the export holds, of a controller that isn't the target's, is certain, and on a platform whose controllers read only the class annotation, like GKE's, the annotation is
func (t *translator) unshownPublic(out map[string]any, facts *capability.IngressFacts) (string, bool) {
	in := t.tgt.Translate.Ingress
	if !slices.ContainsFunc(in.Controllers, func(r capability.IngressReader) bool { return r.Controller != "" }) {
		return "", false
	}
	if facts == nil {
		facts = &capability.IngressFacts{}
	}
	ann := (&unstructured.Unstructured{Object: out}).GetAnnotations()
	cls, named, _ := unstructured.NestedString(out, "spec", "ingressClassName")
	if _, held := facts.Classes[cls]; ann[ingressClassAnnotation] == "" && named && held {
		return "", false
	}
	// a default IngressClass takes only an Ingress naming no class, one naming a class is taken by an IngressClass of that name
	// https://kubernetes.io/docs/concepts/services-networking/ingress/#default-ingress-class
	may := "an IngressClass of that name the export doesn't hold may be"
	if ann[ingressClassAnnotation] == "" && !named {
		may = "a default IngressClass the export doesn't hold may be"
	}
	// a public setting counts wherever it came from, one carried from the source proves nothing there unless the source's own controller read it, which sourceProof alone decides
	for _, k := range sortedKeys(in.External) {
		if v, ok := ann[k]; ok && v == in.External[k] {
			return fmt.Sprintf("class %s, which the export can't show is served by none of %s's controllers, %s, and %s: %s builds it public there", ingressClassOf(out, facts), t.tgt.Name, may, k, v), true
		}
	}
	return "", false
}

// unshownMarked tells if a written Ingress, which none of the target's controllers serves by what the export shows, carries a key some cloud's Ingress controller decides exposure by, saying why
// a value marking it internal or one SetDrift can't read, never a public one,
// like alb.ingress.kubernetes.io/scheme: internal on a class whose IngressClass the export doesn't hold, which the AWS Load Balancer Controller may have served internal, while a class of that name on the target may build it public
// only an IngressClass the export holds is certain, a class carried as it is with no such key on it builds as it did
// the key is read on the source, a translation drops another cloud's keys, which doesn't make it read, and a known source's own controllers read only its own cloud's keys
// the target's own internal setting written on such a class proves nothing either, an IngressClass of that name may be any controller's
func (t *translator) unshownMarked(src, out map[string]any, facts *capability.IngressFacts) (string, bool) {
	if facts == nil {
		facts = &capability.IngressFacts{}
	}
	cls, named, _ := unstructured.NestedString(out, "spec", "ingressClassName")
	if _, held := facts.Classes[cls]; (&unstructured.Unstructured{Object: out}).GetAnnotations()[ingressClassAnnotation] == "" && named && held {
		return "", false
	}
	ann := (&unstructured.Unstructured{Object: src}).GetAnnotations()
	for _, pl := range t.m.Platforms {
		// on a known source only its own cloud's keys did anything
		if t.m.For(t.from) != nil && pl.Distribution != t.from {
			continue
		}
		in := pl.Translate.Ingress
		for _, k := range append(sortedKeys(in.Internal), in.ExposureAnnotation) {
			v, ok := ann[k]
			if !ok || k == "" || k == ingressClassAnnotation {
				continue
			}
			// a public value marks nothing internal, it's carried as the source had it
			if ext, has := in.External[k]; has && strings.EqualFold(strings.TrimSpace(v), ext) {
				continue
			}
			if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil && !b {
				continue
			}
			return fmt.Sprintf("class %s, which the export can't show is served by none of %s's controllers, carrying %s: %s, %s's key for its exposure, so an IngressClass of that name the export doesn't hold may build it otherwise", ingressClassOf(out, facts), t.tgt.Name, k, v, pl.Name), true
		}
	}
	return "", false
}

// ingressClassOf names an Ingress's class as its controller resolves it, its class annotation, else its spec.ingressClassName with the controller of that IngressClass in facts
func ingressClassOf(ing map[string]any, facts *capability.IngressFacts) string {
	u := &unstructured.Unstructured{Object: ing}
	if v, ok := u.GetAnnotations()[ingressClassAnnotation]; ok {
		return strconv.Quote(v) + " by annotation"
	}
	n, named, _ := unstructured.NestedString(ing, "spec", "ingressClassName")
	if !named {
		return "(none)"
	}
	ctl := ""
	if facts != nil {
		if o, ok := facts.Classes[n]; ok {
			ctl, _, _ = unstructured.NestedString(o, "spec", "controller")
		}
	}
	return strconv.Quote(n) + " of controller " + strconv.Quote(ctl)
}

// unreadableExposure says a value the target can't read as an exposure, quoted and with nothing hidden, and the spellings it reads
func unreadableExposure(key, value string, accepted []string, target string) string {
	quoted := make([]string, len(accepted))
	for i, a := range accepted {
		quoted[i] = strconv.Quote(a)
	}
	return fmt.Sprintf("its annotation %s is %s, which %s doesn't read as an exposure, so it may build a public load balancer. Write one of %s, as written", key, strconv.Quote(shellmd.Comment(value)), target, strings.Join(quoted, ", "))
}

// unreadableType says a load balancer type value the target's controllers don't take, quoted and with nothing hidden, and the values they take
func unreadableType(types *capability.ProvisionerTypes, value, target string) string {
	quoted := make([]string, len(types.Values))
	for i, v := range types.Values {
		quoted[i] = strconv.Quote(v.Value)
	}
	return fmt.Sprintf("its annotation %s is %s, which none of %s's controllers takes as a type, so another may build it, public. Write one of %s, as written", types.Annotation, strconv.Quote(shellmd.Comment(value)), target, strings.Join(quoted, ", "))
}

// sourceProof gives back what the source proves of a Service's, Ingress's or Gateway's exposure, internal, external, none or empty for unknown, with what it went by
// only the keys and classes the source's own controllers honor are proof, read by ExposureProof, a mode or a profile is a request, never proof
// where they prove nothing a person's answer to the source's own exposure decision stands in, a default never does
// facts are what an Ingress's controller reads on the source
func (t *translator) sourceProof(o *unstructured.Unstructured, facts *capability.IngressFacts) (string, string) {
	// invoking ExposureProof, its defined in pkg/capability/exposureproof.go
	x, by := t.m.ExposureProof(o.Object, t.from, t.comps, facts)
	if x != capability.ProofUnknown {
		return x, by
	}
	if c, ok := t.chose[o.GetKind()+"/"+qualified(o)]; ok {
		return c, "as you chose"
	}
	if by == "" {
		by = "SetDrift can't read it for certain"
	}
	return x, by
}

// personChose tells if a decision raised since the first asked of the translation's decisions was answered by a person, in translate-decisions.yaml, not by its default
func (t *translator) personChose(asked int) bool {
	return slices.ContainsFunc(t.r.Decisions[asked:], func(d Decision) bool { return d.Choose != "" })
}

// answered tells if a person answered the decision of a feature, not its default
func (t *translator) answered(feature string) bool {
	i := slices.IndexFunc(t.r.Decisions, func(d Decision) bool { return d.Feature == feature })
	return i >= 0 && t.r.Decisions[i].Choose != ""
}

// isService, isIngress and isGateway tell an object's kind, a core Service, a networking Ingress and a Gateway API Gateway
func isService(o *unstructured.Unstructured) bool {
	return o.GroupVersionKind().Group == "" && o.GetKind() == "Service"
}

func isIngress(o *unstructured.Unstructured) bool {
	g := o.GroupVersionKind().Group
	return (g == "networking.k8s.io" || g == "extensions") && o.GetKind() == "Ingress"
}

func isGateway(o *unstructured.Unstructured) bool {
	return o.GroupVersionKind().Group == "gateway.networking.k8s.io" && o.GetKind() == "Gateway"
}

// ingressFact tells if an object is one an Ingress's controller reads besides the Ingress, an IngressClass, its params or an NginxIngressController
func ingressFact(o *unstructured.Unstructured) bool {
	k := o.GetKind()
	return k == "IngressClass" || k == "IngressClassParams" || k == "NginxIngressController"
}

// refOf names an object for people, like Service shop/web
func refOf(o *unstructured.Unstructured) string {
	return strings.TrimPrefix(o.GetKind()+" "+qualified(o), " ")
}

// sortedKeys gives back a map's keys in order
func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	slices.Sort(ks)
	return ks
}

// render gives back a copy of an object with JSON patch ops applied, add, replace and remove through maps and lists, as kustomize applies the overlay
func render(obj map[string]any, ops []Op) (map[string]any, error) {
	out, _ := jsonValue(obj).(map[string]any)
	if out == nil {
		return nil, fmt.Errorf("not an object")
	}
	for _, op := range ops {
		if err := applyPatchOp(out, op); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// applyPatchOp applies one JSON patch op to doc in place
func applyPatchOp(doc map[string]any, op Op) error {
	steps := strings.Split(strings.TrimPrefix(op.Path, "/"), "/")
	for i, s := range steps {
		steps[i] = strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
	}
	val := jsonValue(op.Value)
	// walk goes down the steps from cur, a map or a list, applies the op at the last, and gives back cur, a list may grow or shrink
	var walk func(cur any, rest []string) (any, error)
	walk = func(cur any, rest []string) (any, error) {
		k := rest[0]
		last := len(rest) == 1
		switch c := cur.(type) {
		case map[string]any:
			if last {
				switch op.Op {
				case "add", "replace":
					c[k] = val
				case "remove":
					if _, ok := c[k]; !ok {
						return nil, fmt.Errorf("%s: nothing to remove", op.Path)
					}
					delete(c, k)
				default:
					return nil, fmt.Errorf("%s: op %s isn't one translate writes", op.Path, op.Op)
				}
				return c, nil
			}
			next, ok := c[k]
			if !ok {
				return nil, fmt.Errorf("%s: no %s", op.Path, k)
			}
			n, err := walk(next, rest[1:])
			if err != nil {
				return nil, err
			}
			c[k] = n
			return c, nil
		case []any:
			i := len(c)
			if k != "-" {
				n, err := strconv.Atoi(k)
				if err != nil || n < 0 || n > len(c) {
					return nil, fmt.Errorf("%s: no index %s", op.Path, k)
				}
				i = n
			}
			if last {
				switch {
				case op.Op == "add":
					return slices.Insert(c, i, val), nil
				case i == len(c):
					return nil, fmt.Errorf("%s: no index %s", op.Path, k)
				case op.Op == "replace":
					c[i] = val
					return c, nil
				case op.Op == "remove":
					return slices.Delete(c, i, i+1), nil
				}
				return nil, fmt.Errorf("%s: op %s isn't one translate writes", op.Path, op.Op)
			}
			if i == len(c) {
				return nil, fmt.Errorf("%s: no index %s", op.Path, k)
			}
			n, err := walk(c[i], rest[1:])
			if err != nil {
				return nil, err
			}
			c[i] = n
			return c, nil
		}
		return nil, fmt.Errorf("%s: %s isn't in a map or list", op.Path, k)
	}
	if len(steps) == 0 || op.Path == "" {
		return fmt.Errorf("an op with no path")
	}
	_, err := walk(doc, steps)
	return err
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
