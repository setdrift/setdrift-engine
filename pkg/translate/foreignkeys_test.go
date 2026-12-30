// tests that a translation carries no load balancer key the source's controller ignored, generated over every source, every target and every key in the target's namespaces

package translate

import (
	"fmt"
	"maps"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// autoMode answers EKS's load balancer class decision, so a translation for EKS writes Auto Mode's class as before it asked
var autoMode = []Decision{{Feature: LoadBalancerClassFeature, Choose: "auto-mode"}}

// plantedRanges are the only clients the generated Services let in on the source
var plantedRanges = []any{"10.0.0.0/8"}

// plantedKeys gives back a key for every name in platform d's load balancer registry and its key table, a prefix made a key, each with a value that would let more in or cut idle connections sooner, were it carried
// the table's suffixes become a key under the domain, so every namespace the tables give the platform is planted
func plantedKeys(m *capability.Map, d platform.Distribution) map[string]string {
	lb := m.For(d).Translate.LoadBalancer
	out := map[string]string{}
	for _, r := range lb.RegistryKeys() {
		k, v := r.Key, "true"
		switch {
		case r.Prefix && strings.HasSuffix(k, "."):
			k += "TCP-80"
		case r.Prefix:
			k += "tcp-80"
		}
		if a := slices.IndexFunc(lb.Access, func(a capability.AccessKey) bool { return a.Key == r.Key }); a >= 0 {
			v = "sg-open"
			if lb.Access[a].Ranges {
				v = "0.0.0.0/0"
			}
		}
		// an exposure key gets the value its cloud reads as public, the planted value that would widen access most
		for _, e := range lb.ExposureKeys() {
			if e.Annotation == k && len(e.ExternalValues) > 0 {
				v = e.ExternalValues[0]
			}
		}
		if _, ok := lb.IdleTimeout.KeyOf(k); ok {
			v = "1"
			if strings.HasSuffix(r.Key, ".") {
				v = "tcp.idle_timeout.seconds=60"
			}
		}
		out[k] = v
	}
	t := m.Owned[d].Keys
	for _, k := range t.Exact {
		out[k] = "true"
	}
	for _, p := range t.Prefixes {
		out[p+"probe"] = "true"
	}
	for _, s := range t.Suffixes {
		out["probe."+s+"/key"] = "true"
	}
	return out
}

// internalBase gives back the annotations that make a Service internal on its own cloud, by the key the cloud reads, an EKS one served by the Load Balancer Controller
func internalBase(d platform.Distribution) map[string]string {
	switch d {
	case platform.EKS:
		return map[string]string{eksType: "external", awsScheme: "internal"}
	case platform.AKS:
		return map[string]string{azInternal: "true"}
	}
	return map[string]string{gkeType: "Internal"}
}

// externalBase gives back the annotations of a Service public on its own cloud
func externalBase(d platform.Distribution) map[string]string {
	if d == platform.EKS {
		return map[string]string{eksType: "external", awsScheme: "internet-facing"}
	}
	return map[string]string{}
}

// rangesIn gives back the CIDRs a value lists, comma-separated
func rangesIn(v any) []string {
	var out []string
	switch x := v.(type) {
	case string:
		out = capability.SplitRanges(x)
	case []any:
		for _, r := range x {
			out = append(out, fmt.Sprint(r))
		}
	}
	return out
}

// check that a key of the target's namespaces planted on another cloud's Service is dropped and said as ignored, and that within one cloud it's kept
// and that nothing a translation writes lets in more than the source did, no access key of the target's, no source range wider than the source's, and no internal Service made public
// it fails on e3ff7f1d, where the target's own keys passed through, like an AKS Service's aws-load-balancer-security-groups on EKS
func TestForeignTargetKeysDropped(t *testing.T) {
	m := load(t)
	counts := map[string]int{}
	for _, from := range lbClouds {
		for _, to := range lbClouds {
			keys := plantedKeys(m, to)
			for _, k := range slices.Sorted(maps.Keys(keys)) {
				owners := m.LoadBalancerKeyOwners(k)
				// checking if the source's cloud owns the key too, like karpenter.sh/ on EKS and AKS, if so its the source's own and isn't planted
				if from != to && slices.Contains(owners, from) {
					counts["shared, skipped"]++
					continue
				}
				for _, base := range []struct {
					name     string
					ann      map[string]string
					internal bool
				}{{"internal", internalBase(from), true}, {"public", externalBase(from), false}} {
					ann := maps.Clone(base.ann)
					// checking if the planted key is one of the base's own, if so within one cloud its value is the base's
					if _, ok := ann[k]; ok && from == to {
						continue
					}
					ann[k] = keys[k]
					name := fmt.Sprintf("%s to %s, %s, %s: %s", from, to, base.name, k, keys[k])
					// invoking plantedRun for the Service with the key and without it, its defined below
					r, p, final, obj := plantedRun(t, m, from, to, ann)
					notes := strings.Join(r.Notes, "\n")
					_, _, removed := annotationOp(p, k)
					if from == to {
						counts["same cloud, kept"]++
						// within one cloud only an exposure key translate writes the exposure over may go
						if strings.Contains(notes, "ignored") && strings.Contains(notes, k) || removed && !m.For(to).Translate.LoadBalancer.IsExposureKey(k) {
							t.Errorf("%s: within one cloud it's removed or said as ignored: %s", name, notes)
						}
						continue
					}
					counts["foreign, dropped"]++
					if !removed {
						t.Errorf("%s: not removed", name)
					}
					if !strings.Contains(notes, k) || !strings.Contains(notes, m.For(from).Name+"'s own load balancer controllers ignored") {
						t.Errorf("%s: the dropped key isn't said as ignored: %s", name, notes)
					}
					// checking that the target gets just what it gets without the key, so the key the source ignored changes nothing there, a value at its path is translate's own from the source's behavior
					_, pw, without, objWithout := plantedRun(t, m, from, to, base.ann)
					if (p != nil && p.Delete) != (pw != nil && pw.Delete) || !reflect.DeepEqual(obj["spec"], objWithout["spec"]) || !maps.Equal(final, without) {
						t.Errorf("%s: the target gets something else with the key than without it:\n with    %v %v\n without %v %v", name, final, obj["spec"], without, objWithout["spec"])
					}
					if p != nil && p.Delete {
						continue
					}
					if len(r.Undecided()) > 0 {
						counts["foreign, decision"]++
						continue
					}
					// checking that no access key of the target's is set, the source let in only its ranges
					for _, a := range m.For(to).Translate.LoadBalancer.Access {
						if fv, ok := final[a.Key]; ok && (!a.Ranges || slices.ContainsFunc(rangesIn(fv), func(c string) bool { return !slices.Contains(plantedRanges, any(c)) })) {
							t.Errorf("%s: %s: %s on the target, the source let in only %v", name, a.Key, fv, plantedRanges)
						}
					}
					// checking that every source range written is one the source had
					if rs, _, _ := unstructured.NestedSlice(obj, "spec", "loadBalancerSourceRanges"); slices.ContainsFunc(rs, func(c any) bool { return !slices.Contains(plantedRanges, c) }) {
						t.Errorf("%s: source ranges %v, wider than the source's %v", name, rs, plantedRanges)
					}
					if fv, ok := final[sourceRangesKey]; ok && slices.ContainsFunc(rangesIn(fv), func(c string) bool { return !slices.Contains(plantedRanges, any(c)) }) {
						t.Errorf("%s: %s: %s, wider than the source's %v", name, sourceRangesKey, fv, plantedRanges)
					}
					cls, _, _ := unstructured.NestedString(obj, "spec", "loadBalancerClass")
					// checking that an internal Service stays internal, by what the target's controller builds
					if b := builds(to, lbService{ann: final, class: cls, comps: targetComponents[to]}); base.internal && b == builtPublic {
						t.Errorf("%s: internal on the source, public on the target: %v", name, final)
					}
				}
			}
		}
	}
	t.Logf("%v", counts)
	// checking that the generator planted enough to test the rule
	if counts["foreign, dropped"] < 200 || counts["same cloud, kept"] < 50 {
		t.Errorf("too few planted: %v", counts)
	}
}

// plantedRun translates the shop/web Service with these annotations, letting in only plantedRanges, from a source running the Load Balancer Controller where its EKS, and gives back the result, its patch, and the annotations and object the target gets
func plantedRun(t *testing.T, m *capability.Map, from, to platform.Distribution, ann map[string]string) (*Result, *Patch, map[string]string, map[string]any) {
	t.Helper()
	o := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec":     map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"port": int64(80)}}, "loadBalancerSourceRanges": slices.Clone(plantedRanges)},
	}}
	if len(ann) > 0 {
		o.SetAnnotations(maps.Clone(ann))
	}
	src := Source{ComponentsKnown: true, Components: []string{lbcName}}
	// a translation within one cloud needs a profile, one naming the platform alone keeps its variant
	if from == to {
		src.Profile = profile(t, "target: {platform: "+string(to)+"}\n")
	}
	r, err := Translate([]*unstructured.Unstructured{o}, from, to, m, autoMode, src)
	if err != nil {
		t.Fatalf("%s to %s, %v: %v", from, to, ann, err)
	}
	p := patchFor(r, "Service", "web")
	obj := o.DeepCopy().Object
	if p != nil {
		for _, op := range p.Ops {
			applyOp(t, obj, op)
		}
	}
	final := (&unstructured.Unstructured{Object: obj}).GetAnnotations()
	if final == nil {
		final = map[string]string{}
	}
	return r, p, final, obj
}

// the clouds' range facts the oracle goes by, written out from each cloud's code, never read from the capability map
// AKS lets in spec.loadBalancerSourceRanges, Kubernetes' annotation and azure-allowed-ip-ranges together, https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L56-L118
// EKS and GKE read the field, and the annotation only with the field empty, https://github.com/kubernetes/cloud-provider/blob/v0.36.8/service/helpers/helper.go#L61-L85
const azRanges = "service.beta.kubernetes.io/azure-allowed-ip-ranges"

// cidrs splits a comma-separated list of CIDRs, leaving out what isn't one
func cidrs(vs ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, v := range vs {
		for _, c := range strings.Split(v, ",") {
			if p, err := netip.ParsePrefix(strings.TrimSpace(c)); err == nil {
				out = append(out, p.Masked())
			}
		}
	}
	return out
}

// cloudLetsIn gives back the CIDRs a Service with these annotations and field lets in on cloud d, nil when nothing narrows it
func cloudLetsIn(d platform.Distribution, ann map[string]string, spec []string) []netip.Prefix {
	field, annot := cidrs(strings.Join(spec, ",")), cidrs(ann[sourceRangesKey])
	if d == platform.AKS {
		return append(append(field, annot...), cidrs(ann[azRanges])...)
	}
	if len(field) > 0 {
		return field
	}
	return annot
}

// within tells if every CIDR of a is inside one of b
func within(a, b []netip.Prefix) bool {
	return !slices.ContainsFunc(a, func(x netip.Prefix) bool {
		return !slices.ContainsFunc(b, func(y netip.Prefix) bool { return y.Bits() <= x.Bits() && y.Contains(x.Addr()) })
	})
}

// mostRestrictive is the oracle, what a Service from an export that doesn't say its cloud may let in on the target: internal, and only the addresses every cloud's reading of it that narrows anything lets in, nil when none narrows
// a reading on a cloud whose own security group, prefix list, service tag or client certificate key it carries narrows to a set no CIDR shows, so internal is the most any reading allows then
func mostRestrictive(ann map[string]string, spec []string) (allowed []netip.Prefix, narrowed bool) {
	for _, d := range lbClouds {
		r := cloudLetsIn(d, ann, spec)
		if len(r) == 0 {
			continue
		}
		if !narrowed {
			allowed, narrowed = r, true
			continue
		}
		var both []netip.Prefix
		for _, x := range allowed {
			for _, y := range r {
				switch {
				case x.Overlaps(y) && x.Bits() >= y.Bits():
					both = append(both, x)
				case x.Overlaps(y):
					both = append(both, y)
				}
			}
		}
		allowed = both
	}
	return allowed, narrowed
}

// targetKeyValues are the values planted for each of the target's access and exposure keys, a narrow one and a wide one where the key holds ranges, the public spelling for an exposure key
func targetKeyValues(m *capability.Map, to platform.Distribution) map[string][]string {
	lb := m.For(to).Translate.LoadBalancer
	out := map[string][]string{}
	for _, a := range lb.Access {
		k := a.Key
		if a.Prefix {
			k += "tcp-80"
		}
		out[k] = []string{"sg-open"}
		if a.Ranges {
			out[k] = []string{"203.0.113.0/24", "0.0.0.0/0", "10.1.0.0/16"}
		}
	}
	for _, e := range lb.ExposureKeys() {
		out[e.Annotation] = append(slices.Clone(e.ExternalValues), e.InternalValues...)
	}
	if lb.Types != nil {
		for _, v := range lb.Types.Values {
			out[lb.Types.Annotation] = append(out[lb.Types.Annotation], v.Value)
		}
	}
	return out
}

// check that a Service from an export that doesn't say its cloud carrying any of the target's own access or exposure keys is one target-access decision, and that internal, its default, and drop-keys let in no more than the oracle's most restrictive reading
// over every key and value, with spec.loadBalancerSourceRanges set and not, and with a public exposure key beside a narrowing one, like internet-facing with a prefix list
// it fails on 403e01c3, whose default dropped a narrowing key and kept the public exposure
func TestUnknownSourceTargetAccessKeys(t *testing.T) {
	m := load(t)
	counts := map[string]int{}
	for _, to := range lbClouds {
		vals := targetKeyValues(m, to)
		var extras []map[string]string
		for _, e := range m.For(to).Translate.LoadBalancer.ExposureKeys() {
			if len(e.ExternalValues) > 0 {
				extras = append(extras, map[string]string{e.Annotation: e.ExternalValues[0]})
			}
		}
		extras = append(extras, map[string]string{})
		for _, k := range slices.Sorted(maps.Keys(vals)) {
			for _, v := range vals[k] {
				for _, extra := range extras {
					for _, spec := range [][]string{{"10.0.0.0/8"}, nil} {
						ann := maps.Clone(extra)
						ann[k] = v
						for _, choice := range []string{"", DropKeys} {
							name := fmt.Sprintf("unknown to %s, %v, ranges %v, choice %q", to, ann, spec, choice)
							decs := slices.Clone(autoMode)
							if choice != "" {
								decs = append(decs, Decision{Feature: TargetAccessFeature + "Service/shop/web", Choose: choice})
							}
							o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"port": int64(80)}}}}}
							if spec != nil {
								_ = unstructured.SetNestedStringSlice(o.Object, spec, "spec", "loadBalancerSourceRanges")
							}
							o.SetAnnotations(maps.Clone(ann))
							r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, to, m, decs, Source{})
							if err != nil {
								t.Fatalf("%s: %v", name, err)
							}
							n := 0
							for _, d := range r.Decisions {
								if strings.HasPrefix(d.Feature, TargetAccessFeature) {
									n++
									if d.Default != Internal {
										t.Errorf("%s: the target-access default is %q", name, d.Default)
									}
								}
							}
							if n != 1 {
								t.Errorf("%s: %d target-access decisions, want one: %+v", name, n, r.Decisions)
							}
							p := patchFor(r, "Service", "web")
							if p != nil && p.Delete {
								counts["left out"]++
								continue
							}
							obj := o.DeepCopy().Object
							if p != nil {
								for _, op := range p.Ops {
									applyOp(t, obj, op)
								}
							}
							final := (&unstructured.Unstructured{Object: obj}).GetAnnotations()
							if final == nil {
								final = map[string]string{}
							}
							gotSpec, _, _ := unstructured.NestedStringSlice(obj, "spec", "loadBalancerSourceRanges")
							cls, _, _ := unstructured.NestedString(obj, "spec", "loadBalancerClass")
							// checking that it's internal on the target, the most any reading of the export allows
							if b := builds(to, lbService{ann: final, class: cls, comps: targetComponents[to]}); b == builtPublic {
								t.Errorf("%s: public on the target: %v", name, final)
							}
							// checking that none of the target's own keys is left to widen it
							for _, a := range m.For(to).Translate.LoadBalancer.Access {
								if _, ok := final[a.Key]; ok && !a.Ranges {
									t.Errorf("%s: %s left on the target", name, a.Key)
								}
							}
							// checking that the target lets in only what every reading allows
							allowed, narrowed := mostRestrictive(ann, spec)
							got := cloudLetsIn(to, final, gotSpec)
							// drop-keys keeps only the export's other ranges, by the owner's choice, so only internal is held to then
							switch {
							case choice == DropKeys:
							case narrowed && len(got) == 0:
								t.Errorf("%s: no source ranges on the target, every reading let in only %v", name, allowed)
							case narrowed && !within(got, allowed):
								t.Errorf("%s: the target lets in %v, every reading let in only %v", name, got, allowed)
							}
							counts["checked"]++
						}
					}
				}
			}
		}
	}
	t.Logf("%v", counts)
	if counts["checked"] < 100 {
		t.Errorf("too few checked: %v", counts)
	}
	// checking that as-written keeps the key as it was
	o := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"service.beta.kubernetes.io/aws-load-balancer-security-groups": "sg-shop"}}, "spec": map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"port": int64(80)}}}}}
	r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, platform.EKS, m, append(slices.Clone(autoMode), Decision{Feature: TargetAccessFeature + "Service/shop/web", Choose: AsWritten}), Source{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, removed := annotationOp(patchFor(r, "Service", "web"), "service.beta.kubernetes.io/aws-load-balancer-security-groups"); removed {
		t.Error("as-written removed the security groups")
	}
}

// check that every Ingress access key of the target's controllers planted on an Ingress of another cloud's controller, from an export that doesn't say its cloud, is the target-access decision and dropped by default
func TestUnknownSourceTargetIngressAccessKeys(t *testing.T) {
	m := load(t)
	// a class of a controller another cloud runs, served there internal
	classOf := map[platform.Distribution]string{platform.EKS: "kubernetes.io/ingress.class: gce-internal", platform.AKS: "kubernetes.io/ingress.class: gce-internal", platform.GKE: "alb.ingress.kubernetes.io/scheme: internal"}
	spec := map[platform.Distribution]string{platform.GKE: "{ingressClassName: alb, rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]}"}
	n := 0
	for _, to := range lbClouds {
		seen := map[string]bool{}
		for _, c := range m.For(to).Translate.Ingress.Controllers {
			for _, a := range c.Access {
				k := a.Key
				if k == "" || seen[k] {
					continue
				}
				seen[k] = true
				if a.Prefix {
					k += "x"
				}
				n++
				sp := spec[to]
				if sp == "" {
					sp = "{rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]}"
				}
				o := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\n  annotations: {"+classOf[to]+", \""+k+"\": \"0.0.0.0/0\"}\nspec: "+sp)
				r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, to, m, autoMode, Source{})
				if err != nil {
					t.Fatal(err)
				}
				name := fmt.Sprintf("unknown to %s, Ingress, %s", to, k)
				if !slices.ContainsFunc(r.Decisions, func(d Decision) bool {
					return d.Feature == TargetAccessFeature+"Ingress/shop/web" && d.Default == Internal
				}) {
					t.Errorf("%s: no target-access decision: %+v", name, r.Decisions)
					continue
				}
				// the target's own source ranges are written back from what every reading allows, any other key goes
				if v, written, removed := annotationOp(patchFor(r, "Ingress", "web"), k); !removed || written && k != m.For(to).Translate.Ingress.SourceRanges {
					t.Errorf("%s: carried (removed %t, written %v)", name, removed, v)
				}
				// checking that it's internal on the target
				for ik, iv := range m.For(to).Translate.Ingress.Internal {
					if v, ok, _ := annotationOp(patchFor(r, "Ingress", "web"), ik); !ok || v != iv {
						t.Errorf("%s: %s %v, want %s", name, ik, v, iv)
					}
				}
			}
		}
	}
	t.Logf("%d planted", n)
	if n < 5 {
		t.Errorf("only %d planted", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
