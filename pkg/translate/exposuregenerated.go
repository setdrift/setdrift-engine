// reads the cloud load balancer keys a controller SetDrift doesn't model may copy onto a Service it makes, from a Gateway of its class, its parameters or any other object
// SetDrift can't tell whether a controller copies them, so where the target would build another exposure than the source, its asked

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// gatewayKeys are where a Gateway holds the annotations its controller may copy, its own and its infrastructure's
// each is its own map, a controller reads one of them by its own rule, never the two merged unless it's unknown
var gatewayKeys = [][]string{{"metadata", "annotations"}, {"spec", "infrastructure", "annotations"}}

// how a Gateway's controller picks the annotations it copies onto the Service it makes
const (
	// readsUnknown is a controller SetDrift doesn't know, it may read either map or both, so a key in either may count
	readsUnknown = iota
	// readsInfra copies only the infrastructure's, like Envoy Gateway, which never copies the Gateway's own
	// https://github.com/envoyproxy/gateway/blob/v1.6.1/internal/gatewayapi/translator.go#L497-L506
	readsInfra
	// readsIstio copies the infrastructure's when it's set, even empty, else the Gateway's own
	// https://github.com/istio/istio/blob/6b1e24220efb/pilot/pkg/config/kube/gatewaycommon/deploymentcontroller.go#L556-L575
	readsIstio
)

// gatewayControllers are the GatewayClass controllers whose rule SetDrift knows, by controllerName
var gatewayControllers = map[string]int{
	"istio.io/gateway-controller":                   readsIstio,
	"gateway.envoyproxy.io/gatewayclass-controller": readsInfra,
}

// gatewayReads gives back how a Gateway's controller picks its annotations, by its GatewayClass in the export, or Istio's own class istio when the export has none of that name
func (t *translator) gatewayReads(obj map[string]any) int {
	cls, _, _ := unstructured.NestedString(obj, "spec", "gatewayClassName")
	if ctl, ok := t.gatewayClasses[cls]; ok {
		return gatewayControllers[ctl]
	}
	if cls == "istio" {
		return readsIstio
	}
	return readsUnknown
}

// gatewayReadings gives back each set of annotations a Gateway's controller may copy, one for a known controller, each map alone and the two merged either way for an unknown one
func gatewayReadings(obj map[string]any, reads int) []map[string]string {
	own, _ := at(obj, gatewayKeys[0]).(map[string]any)
	infra, set := at(obj, gatewayKeys[1]).(map[string]any)
	switch {
	case reads == readsInfra, reads == readsIstio && set:
		return []map[string]string{stringsOf(infra)}
	case reads == readsIstio:
		return []map[string]string{stringsOf(own)}
	}
	ownFirst, infraFirst := stringsOf(own), stringsOf(infra)
	maps.Copy(ownFirst, stringsOf(infra))
	maps.Copy(infraFirst, stringsOf(own))
	return []map[string]string{stringsOf(infra), stringsOf(own), ownFirst, infraFirst}
}

// keySite is one set of annotations a controller may put on a Service, the maps it comes from by path, or the text it sits in, which can't be rewritten
// a Gateway's site is its two maps, read by its controller's rule
type keySite struct {
	paths   [][]string
	text    string
	gateway bool
}

// readings gives back each set of annotations a site's controller may copy from an object, with a Gateway's controller's rule
func (t *translator) readings(obj map[string]any, s keySite) []map[string]string {
	if s.gateway {
		return gatewayReadings(obj, t.gatewayReads(obj))
	}
	ann, _ := annotationsIn(obj, s.paths)
	return []map[string]string{ann}
}

// sourceReads reads the source's exposure of a site, empty unless every reading its controller may make proves the same one
func (t *translator) sourceReads(obj map[string]any, s keySite) string {
	src := ""
	for i, ann := range t.readings(obj, s) {
		// invoking GeneratedProof, the source's proof for keys a controller copies, its defined in pkg/capability/exposureproof.go
		e, _ := t.m.GeneratedProof(ann, t.from, t.comps)
		if i > 0 && e != src {
			return ""
		}
		src = e
	}
	return src
}

// targetReads reads what a site builds on the target as written, agree false when the readings its controller may make don't build the same, bad for a value the target can't read
func (t *translator) targetReads(obj map[string]any, s keySite) (got string, agree bool, bad string) {
	agree = true
	for i, ann := range t.readings(obj, s) {
		e, _, b := t.generatedExposure(ann)
		if b != "" {
			return "", false, b
		}
		if i > 0 && e != got {
			agree = false
		}
		if i == 0 || e != Internal {
			got = e
		}
	}
	return got, agree, ""
}

// selfManaged tells if a Gateway keeps a class of its own that no platform SetDrift knows has, so its controller makes what it makes
func (t *translator) selfManaged(w *writtenObj) bool {
	cls, _, _ := unstructured.NestedString(w.out, "spec", "gatewayClassName")
	was, _, _ := unstructured.NestedString(w.o.Object, "spec", "gatewayClassName")
	return cls == was && !t.knownGatewayClass(cls)
}

// keyed tells if an object holds a load balancer key a cloud reads, anywhere but its metadata and status
func (t *translator) keyed(obj map[string]any) bool {
	return len(t.keySites(obj)) > 0
}

// keySites finds every place an object holds load balancer keys, each map of them and each text naming one, outside its metadata and status, which no controller copies
// a CustomResourceDefinition only describes objects, so it has none
func (t *translator) keySites(obj map[string]any) []keySite {
	if obj["kind"] == "CustomResourceDefinition" {
		return nil
	}
	var out []keySite
	var walk func(v any, path []string)
	walk = func(v any, path []string) {
		switch c := v.(type) {
		case map[string]any:
			if slices.ContainsFunc(slices.Collect(maps.Keys(c)), t.m.ReadsExposure) {
				out = append(out, keySite{paths: [][]string{slices.Clone(path)}})
			}
			for _, k := range slices.Sorted(maps.Keys(c)) {
				if len(path) > 0 || k != "metadata" && k != "status" {
					walk(c[k], append(path, k))
				}
			}
		case []any:
			for i, x := range c {
				walk(x, append(path, strconv.Itoa(i)))
			}
		case string:
			if t.namesKey(c) {
				out = append(out, keySite{text: c})
			}
		}
	}
	walk(obj, nil)
	return out
}

// namesKey tells if a text names a load balancer key, like a chart's values held as YAML, with its dots escaped or not
func (t *translator) namesKey(s string) bool {
	s = strings.ReplaceAll(s, `\`, "")
	for _, pl := range t.m.Platforms {
		lb := &pl.Translate.LoadBalancer
		if slices.ContainsFunc(lb.ExposureKeys(), func(k capability.ExposureKey) bool { return strings.Contains(s, k.Annotation) }) {
			return true
		}
	}
	return false
}

// annotationsIn merges the annotations at each path of an object, conflict telling two of them disagree on a key
func annotationsIn(obj map[string]any, paths [][]string) (ann map[string]string, conflict bool) {
	ann = map[string]string{}
	for _, path := range paths {
		m, _ := at(obj, path).(map[string]any)
		for k, v := range m {
			s := fmt.Sprint(v)
			if have, ok := ann[k]; ok && have != s {
				conflict = true
			}
			ann[k] = s
		}
	}
	return ann, conflict
}

// at gives back the value at a path of maps and lists, nil when there's none
func at(v any, path []string) any {
	for _, p := range path {
		switch c := v.(type) {
		case map[string]any:
			v = c[p]
		case []any:
			i, err := strconv.Atoi(p)
			if err != nil || i < 0 || i >= len(c) {
				return nil
			}
			v = c[i]
		default:
			return nil
		}
	}
	return v
}

// generatedExposure reads what a Service made with these annotations builds on the target, by the target's own rules for a Service naming no class
func (t *translator) generatedExposure(ann map[string]string) (exposure, by, bad string) {
	svc := map[string]any{"spec": map[string]any{"type": "LoadBalancer"}}
	return t.writtenService(&unstructured.Unstructured{Object: svc}, svc, ann)
}

// readsKeys tells if any of the annotations is one a cloud reads exposure from
func (t *translator) readsKeys(ann map[string]string) bool {
	return slices.ContainsFunc(slices.Collect(maps.Keys(ann)), t.m.ReadsExposure)
}

// copiedSite is a site whose Service the target may build otherwise than the source did, with the source's exposure, empty when it can't be read
type copiedSite struct {
	keySite
	src, got string
}

// copiedKeys reads the Services a controller may make from a Gateway or another object's keys, on the source and on the target as written, and asks where they may differ
func (t *translator) copiedKeys(w *writtenObj) {
	feature := "object/" + w.o.GetKind() + "/" + qualified(w.o)
	// an object already asked about, like another platform's, is settled by that answer
	if slices.ContainsFunc(t.r.Decisions, func(d Decision) bool { return d.Feature == feature }) {
		return
	}
	gw := isGateway(w.o)
	sites := []keySite{{paths: gatewayKeys, gateway: true}}
	if !gw {
		sites = t.keySites(w.out)
	}
	var differ []copiedSite
	text := false
	for _, s := range sites {
		if s.text != "" {
			// text is asked about even within one cloud, a target profile may change the variant and with it the controllers that read it
			text = true
			differ = append(differ, copiedSite{keySite: s})
			continue
		}
		was, wasConflict := annotationsIn(w.o.Object, s.paths)
		now, _ := annotationsIn(w.out, s.paths)
		// a Gateway with no keys on either side builds by each cloud's default for a new Service, which a webhook on either cloud may change, like EKS's Load Balancer Controller or Auto Mode giving it an internal class
		// so its read on both like any other, within one cloud too, where a target profile may change the variant, and the target's components are never known, so the same keys may build otherwise there
		if !gw && !t.readsKeys(was) && !t.readsKeys(now) {
			continue
		}
		// a Gateway's maps are read by its controller's rule, so a key in a map it may not read proves nothing
		src := t.sourceReads(w.o.Object, s)
		got, agree, bad := t.targetReads(w.out, s)
		if bad != "" {
			t.stop("%s: %s", refOf(w.o), bad)
			return
		}
		nowConflict := !agree
		if wasConflict {
			src = ""
		}
		// unknown on the source, it's asked about only where the target may build it public
		if src == "" && !nowConflict && got == Internal {
			continue
		}
		if src == "" || src != got {
			differ = append(differ, copiedSite{keySite: s, src: src, got: got})
		}
	}
	if len(differ) == 0 {
		return
	}
	ref := refOf(w.o)
	what := fmt.Sprintf("%s may have its controller copy these load balancer settings onto a Service it makes, which SetDrift can't tell, and %s may build that Service more or less public than the source did", ref, t.tgt.Name)
	opts := []string{KeepSource, AcceptPublic, LeaveOut}
	// across clouds the secure answer is the default, within one cloud the translation holds for one, keep-source may write back what's public there
	// only where none of the sites is proven either way, a proven one is written as the source built it, and a default could turn it internal with no one choosing
	def := ""
	unproven := !slices.ContainsFunc(differ, func(s copiedSite) bool { return s.src != "" })
	switch {
	case text:
		what += ". Some are held as text SetDrift doesn't rewrite. accept-public carries it as it is, leave-out leaves it out of the translation"
		opts = []string{AcceptPublic, LeaveOut}
		if t.from != t.to && unproven {
			def = LeaveOut
			what += ", which applies by default"
		}
	default:
		what += fmt.Sprintf(". keep-source writes %s's spelling of the source's exposure, internal where it can't be read, accept-public carries it as it is, leave-out leaves it out of the translation", t.tgt.Name)
		if t.from != t.to && unproven {
			def = KeepSource
			what += ". keep-source applies by default"
		}
	}
	if def == "" {
		what += ". The translation holds until you choose"
	}
	what += ", in " + DecisionsFile + " for " + feature
	switch t.decide(Decision{Feature: feature, What: what, Options: opts, Default: def, Basis: Fingerprint([]any{w.o.Object, w.out})}) {
	case KeepSource:
		for _, s := range differ {
			if !t.writeKeys(w, s) {
				// with nothing of the target profile's on it, nothing the person can take out would fix it, so its left out and stays off the internet
				if !t.profileSets(w.o) {
					p := t.patch(w)
					p.Delete = true
					p.Why = append(p.Why, "left out, as decided: even with its load balancer settings written in "+t.tgt.Name+"'s spelling, SetDrift can't read for certain that "+t.tgt.Name+" builds it as the source did, so it stays off the internet")
					return
				}
				t.stop("%s: keep-source was chosen, but the target profile's settings keep %s from building it as the source did. Take them out of the target profile", ref, t.tgt.Name)
				return
			}
		}
		p := t.patch(w)
		p.Why = append(p.Why, "load balancer settings written in "+t.tgt.Name+"'s spelling, as decided. Check the Service its controller makes, SetDrift can't tell if it copies them")
	case AcceptPublic:
		p := t.patch(w)
		p.Why = append(p.Why, "carried with its load balancer settings as they are, as decided")
	case LeaveOut:
		p := t.patch(w)
		p.Delete = true
		p.Why = append(p.Why, "left out of the translation, as decided: "+what)
	}
}

// writeKeys replaces every cloud's exposure keys in a site's maps with the target's for the source's exposure, and tells if the target then builds it so
// an object keeping its own copy where its infrastructure had none keeps what its controller copied from there, so the new map starts with it
func (t *translator) writeKeys(w *writtenObj, s copiedSite) bool {
	p := t.patch(w)
	exp := s.src
	if exp == "" {
		exp = Internal
	}
	want := t.exposureAnnotations(exp, "")
	// a controller SetDrift doesn't know may read either map, so each gets the keys
	unknown := s.gateway && t.gatewayReads(w.out) == readsUnknown
	for i, path := range s.paths {
		have, ok := at(w.out, path).(map[string]any)
		// a Gateway's own annotations are written only where they held keys or its controller may read them, its infrastructure's always
		own := s.gateway && i == 0
		if own && !unknown && !t.readsKeys(stringsOf(have)) {
			continue
		}
		next := map[string]any{}
		if !ok && isGateway(w.o) && t.readsKeys(w.o.GetAnnotations()) {
			kept, _ := at(w.out, gatewayKeys[0]).(map[string]any)
			maps.Copy(next, kept)
		}
		maps.Copy(next, have)
		for k := range next {
			if t.m.ReadsExposure(k) {
				delete(next, k)
			}
		}
		for k, v := range want {
			next[k] = v
		}
		// every map on the way is made, a patch adds only into one that's there
		for n := 1; n < len(path); n++ {
			if at(w.out, path[:n]) == nil {
				t.addKeys(w, p, path[:n], map[string]any{})
			}
		}
		t.addKeys(w, p, path, next)
	}
	out, err := render(w.o.Object, p.Ops)
	if err != nil {
		return false
	}
	w.out = out
	if _, conflict := annotationsIn(out, s.paths); conflict && !s.gateway {
		return false
	}
	got, agree, bad := t.targetReads(out, s.keySite)
	return bad == "" && agree && got == exp
}

// addKeys adds a value at a path to the patch and to the object as read so far
func (t *translator) addKeys(w *writtenObj, p *Patch, path []string, v map[string]any) {
	var b strings.Builder
	for _, s := range path {
		b.WriteString("/" + escape(s))
	}
	op := Op{Op: "add", Path: b.String(), Value: v}
	// a list's item is replaced, adding would insert another
	if _, err := strconv.Atoi(path[len(path)-1]); err == nil {
		op.Op = "replace"
	}
	p.Ops = append(p.Ops, op)
	_ = applyPatchOp(w.out, op)
}

// stringsOf gives back a map's values as text
func stringsOf(m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = fmt.Sprint(v)
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
