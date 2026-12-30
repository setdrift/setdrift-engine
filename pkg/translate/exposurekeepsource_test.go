// tests keep-source never changes a Service's, Ingress's or Gateway's exposure, either way, from each cloud to each cloud, with its class or the class's params missing from the export or there
// a source its objects show public stays public, one they show internal stays internal, and one they can't show stays as the source has it within one cloud, and is never made public across clouds

package translate

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// keepCase is one source object with the objects of the export its controller reads, and the exposure its objects show, empty when they can't show it for certain
type keepCase struct {
	name  string
	objs  []*unstructured.Unstructured
	shows string
}

// the IngressClass states an Ingress is walked in, its IngressClass missing from the export, there with no params, or there naming params the export doesn't hold
const (
	classMissing       = "class missing"
	classPlain         = "class with no params"
	classParamsMissing = "class params missing"
)

// keepCases gives back an internal and a public Service, Ingress and Gateway of cloud from, each Ingress with its IngressClass in every state
func keepCases(t *testing.T, m *capability.Map, from platform.Distribution, lbcScheme string) []keepCase {
	t.Helper()
	ing := func(md, spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop"+md+"}\nspec: {"+spec+"defaultBackend: {service: {name: shop, port: {number: 80}}}}")
	}
	svc := func(md, spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: shop, namespace: shop"+md+"}\nspec: {type: LoadBalancer, "+spec+"ports: [{port: 80}]}")
	}
	class := func(name, ctl, state string) []*unstructured.Unstructured {
		switch state {
		case classPlain:
			return []*unstructured.Unstructured{u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: "+name+"}\nspec: {controller: "+ctl+"}")}
		case classParamsMissing:
			return []*unstructured.Unstructured{u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: "+name+"}\nspec: {controller: "+ctl+", parameters: {apiGroup: elbv2.k8s.aws, kind: IngressClassParams, name: shared}}")}
		}
		return nil
	}
	var cases []keepCase
	add := func(name, shows string, o *unstructured.Unstructured, extra []*unstructured.Unstructured) {
		cases = append(cases, keepCase{name, append([]*unstructured.Unstructured{o}, extra...), shows})
	}
	switch from {
	case platform.EKS:
		// the Load Balancer Controller builds by its default scheme where none is set, internal unless its flag says otherwise, which an export may not show
		dflt := map[string]string{"": Internal, "internal": Internal, "internet-facing": External, capability.SchemeUnread: ""}[lbcScheme]
		for _, state := range []string{classMissing, classPlain, classParamsMissing} {
			for _, sc := range []struct{ md, shows string }{{", annotations: {alb.ingress.kubernetes.io/scheme: internal}", Internal}, {", annotations: {alb.ingress.kubernetes.io/scheme: internet-facing}", External}, {"", dflt}} {
				shows := sc.shows
				// params the export doesn't hold may set the scheme over the annotation
				if state == classParamsMissing {
					shows = ""
				}
				add("Ingress alb, "+state+sc.md, shows, ing(sc.md, "ingressClassName: alb, "), class("alb", "ingress.k8s.aws/alb", state))
			}
		}
		add("Service nlb internal", Internal, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}", "loadBalancerClass: service.k8s.aws/nlb, "), nil)
		add("Service nlb internet-facing", External, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing}", "loadBalancerClass: service.k8s.aws/nlb, "), nil)
		add("Service nlb no scheme", dflt, svc("", "loadBalancerClass: service.k8s.aws/nlb, "), nil)
	case platform.AKS:
		for _, state := range []string{classMissing, classPlain} {
			add("Ingress azure-alb-internal, "+state, Internal, ing("", "ingressClassName: azure-alb-internal, "), class("azure-alb-internal", "alb.networking.azure.io/alb-controller", state))
			add("Ingress azure-alb-external, "+state, External, ing("", "ingressClassName: azure-alb-external, "), class("azure-alb-external", "alb.networking.azure.io/alb-controller", state))
		}
		add("Service internal", Internal, svc(`, annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}`, ""), nil)
		add("Service public", External, svc("", ""), nil)
	case platform.GKE:
		add("Ingress gce-internal", Internal, ing(", annotations: {kubernetes.io/ingress.class: gce-internal}", ""), nil)
		// ingress-gce serves gce only while the cluster's HttpLoadBalancing add-on is on, which an export without --cloud doesn't show
		add("Ingress gce", "", ing(", annotations: {kubernetes.io/ingress.class: gce}", ""), nil)
		add("Service internal", Internal, svc(", annotations: {networking.gke.io/load-balancer-type: Internal}", ""), nil)
		add("Service public", External, svc("", ""), nil)
	}
	if gw := m.For(from).Translate.Gateway; gw != nil {
		for _, cls := range slices.Sorted(maps.Keys(gw.Classes)) {
			add("Gateway "+cls, gw.Classes[cls], u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: "+cls+", listeners: [{name: http, port: 80, protocol: HTTP}]}"), nil)
		}
	}
	return cases
}

// keepProfiles gives back the target profiles a case is walked with, none across clouds, each variant within one, and with each, a set of a label, which changes the object but not its exposure, and a set of the target's public spelling
func keepProfiles(t *testing.T, m *capability.Map, from, to platform.Distribution, o *unstructured.Unstructured) []*targetprofile.Profile {
	t.Helper()
	variants := []string{""}
	if from == to {
		variants = m.For(to).VariantNames()
	}
	key := o.GetKind() + "/shop/shop"
	sets := []map[string]string{nil, {"metadata.labels.team": "shop"}}
	switch {
	case isService(o):
		if pub := m.For(to).Translate.LoadBalancer.External; len(pub) > 0 {
			sets = append(sets, prefixed(pub))
		}
	case isIngress(o):
		if pub := m.For(to).Translate.Ingress.External; len(pub) > 0 {
			sets = append(sets, prefixed(pub))
		}
	}
	var out []*targetprofile.Profile
	for _, v := range variants {
		for _, set := range sets {
			if v == "" && set == nil {
				out = append(out, nil)
				continue
			}
			body := "target:\n  platform: " + string(to) + "\n"
			if v != "" {
				body += "  variant: " + v + "\n"
			}
			if len(set) > 0 {
				body += "objects:\n  " + key + ":\n    set:\n"
				for _, k := range slices.Sorted(maps.Keys(set)) {
					body += "      " + k + ": \"" + set[k] + "\"\n"
				}
			}
			out = append(out, profile(t, body))
		}
	}
	return out
}

// prefixed gives back annotations as a profile's set writes them
func prefixed(ann map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range ann {
		out["metadata.annotations."+k] = v
	}
	return out
}

// keepAnswer translates, answering every open decision keep-source where it's offered, and gives back the result, the error of a stop, and whether a person had to choose something else
func keepAnswer(t *testing.T, m *capability.Map, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source) (*Result, error, bool) {
	t.Helper()
	var earlier []Decision
	for range 6 {
		r, err := Translate(objs, from, to, m, earlier, src)
		if err != nil {
			return nil, err, false
		}
		open := r.Undecided()
		if len(open) == 0 {
			return r, nil, false
		}
		ds := slices.Clone(r.Decisions)
		for i := range ds {
			if !slices.ContainsFunc(open, func(d Decision) bool { return d.Feature == ds[i].Feature }) {
				continue
			}
			if !slices.Contains(ds[i].Options, KeepSource) {
				return r, nil, true
			}
			ds[i].Choose, ds[i].Previous = KeepSource, ""
		}
		earlier = ds
	}
	t.Fatalf("%s to %s: keep-source answers never settle", from, to)
	return nil, nil, false
}

// keepWritten reads a case's object as a result writes it on the target, by the target's own readers, public, internal, none when it's left out or builds nothing, unsure when they can't tell
// and tells if the settings it's built by are the source's own
func keepWritten(t *testing.T, m *capability.Map, c keepCase, r *Result, to platform.Distribution) (built string, same bool) {
	t.Helper()
	o := c.objs[0]
	if p := patchFor(r, o.GetKind(), "shop"); p != nil && p.Delete {
		return builtNone, false
	}
	out := rendered(t, o, r)
	reads := func(k string) bool {
		return m.ReadsExposure(k) || k == ingressClassAnnotation || isIngress(o) && slices.Contains(m.IngressAnnotationOwners(k), to)
	}
	own := func(ann map[string]string) map[string]string {
		return maps.Collect(func(yield func(string, string) bool) {
			for k, v := range ann {
				if reads(k) && !yield(k, v) {
					return
				}
			}
		})
	}
	same = maps.Equal(own(o.GetAnnotations()), own(out.GetAnnotations()))
	for _, f := range [][]string{{"spec", "type"}, {"spec", "loadBalancerClass"}, {"spec", "ingressClassName"}, {"spec", "gatewayClassName"}} {
		was, _, _ := unstructured.NestedFieldNoCopy(o.Object, f...)
		now, _, _ := unstructured.NestedFieldNoCopy(out.Object, f...)
		same = same && reflect.DeepEqual(was, now)
	}
	switch {
	case isService(o):
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "loadBalancerClass")
		ann := map[string]string{}
		// another cloud's keys go unread on the target
		for k, v := range out.GetAnnotations() {
			if m.For(to).Translate.LoadBalancer.IsExposureKey(k) || !slices.ContainsFunc(m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) }) {
				ann[k] = v
			}
		}
		if _, ok := m.For(to).Translate.LoadBalancer.ClassDefaults[cls]; cls != "" && !ok {
			return builtNone, same
		}
		x, _ := m.WrittenExposure(cls, ann, to)
		return map[string]string{External: builtPublic, Internal: builtInternal}[x] + map[bool]string{true: builtUnsure}[x == ""], same
	case isGateway(o):
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "gatewayClassName")
		switch m.GatewayExposure(cls, to) {
		case External:
			return builtPublic, same
		case Internal:
			return builtInternal, same
		}
		return builtUnsure, same
	}
	// the Ingress is read as ingressBuilt reads it, with the class the target's own controller comes with taken to load no params where the variant writes no IngressClass, as translate states it does
	var raw []map[string]any
	for _, x := range c.objs[1:] {
		if p := patchFor(r, x.GetKind(), x.GetName()); p == nil || !p.Delete {
			raw = append(raw, rendered(t, x, r).Object)
		}
	}
	for _, a := range r.Added {
		raw = append(raw, a.Object)
	}
	facts := capability.NewIngressFacts(raw)
	if r.Variant == nil || r.Variant.IngressClass == nil {
		facts.Brought = m.For(to).Translate.Ingress.ClassName
	}
	sv := m.IngressServedBy(out.Object, to, facts)
	if sv == nil || sv.Platform != to {
		return builtUnsure, same
	}
	switch m.ReadIngressExposure(sv, out.Object, facts).Exposure {
	case External:
		return builtPublic, same
	case Internal:
		return builtInternal, same
	}
	return builtUnsure, same
}

// check keep-source, the answer --unmatched keep-source gives, never changes an exposure either way, for every case, every pair of clouds, every target variant and the profile sets above, with the Load Balancer Controller's default scheme read internal, public or not at all
// within one cloud a source left as it was, or only labeled, asks nothing whose objects show its exposure, the round 7 review's within-EKS public alb Ingress with no IngressClass among them
func TestExposureKeepSourceTable(t *testing.T) {
	t.Parallel()
	m := load(t)
	n := 0
	for _, scheme := range []string{"", "internet-facing", capability.SchemeUnread} {
		for _, from := range lbClouds {
			if from != platform.EKS && scheme != "" {
				continue
			}
			for _, c := range keepCases(t, m, from, scheme) {
				for _, to := range lbClouds {
					for _, prof := range keepProfiles(t, m, from, to, c.objs[0]) {
						n++
						src := Source{ComponentsKnown: true, LBCScheme: scheme, Profile: prof}
						name := c.name + ", " + string(from) + " to " + string(to) + " " + profName(prof) + ", scheme " + scheme
						r, err, chose := keepAnswer(t, m, c.objs, from, to, src)
						// a stop changes nothing, it writes no overlay
						if err != nil {
							if !strings.Contains(err.Error(), "can't be applied as written") {
								t.Fatalf("%s: %v", name, err)
							}
							continue
						}
						// an exposure the objects show isn't asked about within one cloud while the profile sets nothing it's read from
						untouched := prof == nil || len(prof.Objects) == 0 || !hasObject(prof, "Service/shop/shop") && !hasObject(prof, "Ingress/shop/shop") || isLabelOnly(prof)
						if from == to && c.shows != "" && untouched {
							r0, err := Translate(c.objs, from, to, m, nil, src)
							if err != nil {
								t.Fatalf("%s: %v", name, err)
							}
							if slices.ContainsFunc(r0.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }) {
								t.Errorf("%s: asked though its exposure is the source's: %+v", name, r0.Decisions)
							}
						}
						if chose {
							continue
						}
						built, same := keepWritten(t, m, c, r, to)
						switch {
						// kept as the source has it within one cloud builds what it built
						case from == to && same:
						case c.shows == Internal && (built == builtPublic || built == builtUnsure):
							t.Errorf("%s: internal on the source, %s after keep-source", name, built)
						case c.shows == External && built != builtPublic && !keptOnSource(r):
							t.Errorf("%s: public on the source, %s after keep-source", name, built)
						case c.shows == "" && from == to && !keptOnSource(r):
							t.Errorf("%s: not known on the source, and keep-source changed its settings, built %s", name, built)
						case c.shows == "" && built == builtPublic && !slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Choose == "" && d.Default == External }):
							t.Errorf("%s: not known on the source, public after keep-source", name)
						}
					}
				}
			}
		}
	}
	t.Logf("%d cases", n)
}

// keptOnSource tells if a decision answered keep-source left the object on the source cluster, a Gateway whose class builds nothing on the target
func keptOnSource(r *Result) bool {
	return slices.ContainsFunc(r.Decisions, func(d Decision) bool {
		return strings.HasPrefix(d.Feature, "object/Gateway/") && d.Choose == KeepSource
	})
}

// isLabelOnly tells if a profile's only set is the label keepProfiles writes
func isLabelOnly(p *targetprofile.Profile) bool {
	for _, o := range p.Objects {
		for k := range o.Set {
			if k != "metadata.labels.team" {
				return false
			}
		}
	}
	return true
}

// hasObject tells if a profile has an objects entry by that key
func hasObject(p *targetprofile.Profile, key string) bool {
	_, ok := p.Objects[key]
	return ok
}

// profName names a profile's variant and sets, for a failure
func profName(p *targetprofile.Profile) string {
	if p == nil {
		return "(no profile)"
	}
	var sets []string
	for _, o := range p.Objects {
		for k, v := range o.Set {
			sets = append(sets, fmt.Sprint(k, "=", v))
		}
	}
	slices.Sort(sets)
	return p.Target.Variant + " " + strings.Join(sets, ",")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
