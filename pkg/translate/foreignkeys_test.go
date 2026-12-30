// tests that a translation carries no load balancer key the source's controller ignored, generated over every source, every target and every key in the target's namespaces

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
)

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
					if !strings.Contains(notes, k) || !strings.Contains(notes, m.For(from).Name+"'s controller ignored") {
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
	r, err := Translate([]*unstructured.Unstructured{o}, from, to, m, nil, src)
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
