// checks that every catalog key of a target that may change who connects, from an export that doesn't say its cloud, is the target-access decision and dropped by default, and that a neutral one isn't asked about
// with the r5 review's probes on every target, GKE's global access beside AKS's internal key and EKS's PrivateLink switch, and the Ingress ranges that let in no address in common asked with no default

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// foreignIngress is the Ingress every case here plants keys on, served internal by another cloud's controller, as TestUnknownSourceTargetIngressAccessKeys's, its annotations and spec
// one of the target's own class is the target's controller's on the source, read as it is
func foreignIngress(to platform.Distribution) (map[string]string, string) {
	rules := "rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]"
	if to == platform.GKE {
		return map[string]string{"alb.ingress.kubernetes.io/scheme": "internal"}, "{ingressClassName: alb, " + rules + "}"
	}
	return map[string]string{"kubernetes.io/ingress.class": "gce-internal"}, "{" + rules + "}"
}

// unknownRun translates one Service or Ingress carrying ann from an export that doesn't say its cloud to target to, with the decisions given, and gives back the result and the object's annotations after its patch
func unknownRun(t *testing.T, m *capability.Map, to platform.Distribution, kind string, ann map[string]string, decs []Decision) (*Result, *Patch, map[string]string) {
	t.Helper()
	var o *unstructured.Unstructured
	if kind == "Service" {
		o = &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Service", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"type": "LoadBalancer", "ports": []any{map[string]any{"port": int64(80)}}}}}
	} else {
		base, spec := foreignIngress(to)
		o = u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\nspec: "+spec)
		for k, v := range ann {
			base[k] = v
		}
		ann = base
	}
	o.SetAnnotations(maps.Clone(ann))
	r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, to, m, append(slices.Clone(autoMode), decs...), Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, kind, "web")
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
	return r, p, final
}

// targetAccessCount gives back how many target-access decisions a result asks
func targetAccessCount(r *Result) int {
	n := 0
	for _, d := range r.Decisions {
		if strings.HasPrefix(d.Feature, TargetAccessFeature) {
			n++
		}
	}
	return n
}

// plantedName gives back a key a catalog entry names, a prefix made a key
func plantedName(k string) string {
	if strings.HasSuffix(k, "-") || strings.HasSuffix(k, ".") {
		return k + "tcp-80"
	}
	return k
}

// check that each catalog key of every target, planted alone on a Service or Ingress of an export that doesn't say its cloud, is asked about and dropped by default unless its effect is neutral, which is carried with no decision
// it fails on e87fda8a, which asked only about access and exposure keys and carried every widening setting, like GKE's global access, with no decision
func TestUnknownSourceCatalogKeysByEffect(t *testing.T) {
	m := load(t)
	counts := map[string]int{}
	for _, to := range lbClouds {
		pl := m.For(to)
		svc := map[string]bool{}
		for _, k := range pl.Translate.LoadBalancer.RegistryKeys() {
			svc[k.Key] = true
		}
		for _, k := range pl.CatalogKeys() {
			kind := "Ingress"
			if svc[k] {
				kind = "Service"
			}
			key := plantedName(k)
			eff := pl.AccessEffect(key)
			name := fmt.Sprintf("unknown to %s, %s, %s (%s)", to, kind, key, eff)
			r, p, final := unknownRun(t, m, to, kind, map[string]string{key: "true"}, nil)
			n := targetAccessCount(r)
			switch {
			case eff == capability.Neutral && n != 0:
				t.Errorf("%s: %d target-access decisions for a neutral key", name, n)
			case eff != capability.Neutral && n != 1:
				t.Errorf("%s: %d target-access decisions, want one", name, n)
			case eff != capability.Neutral && p != nil && p.Delete:
				counts["left out"]++
			// the target's own internal annotation is written back for the exposure, so only another value is kept
			case eff != capability.Neutral && final[key] != "" && final[key] != pl.Translate.LoadBalancer.Internal[key] && final[key] != pl.Translate.Ingress.Internal[key]:
				t.Errorf("%s: kept by default: %v", name, final)
			}
			counts[string(eff)]++
		}
	}
	t.Logf("%v", counts)
	if counts[string(capability.Widens)] < 20 || counts[string(capability.Narrows)] < 15 || counts[string(capability.Neutral)] < 60 {
		t.Errorf("too few keys walked: %v", counts)
	}
}

// check the r5 review's probes on every target: AKS's internal key with GKE's global access, and EKS's PrivateLink switch off, are asked about on their own cloud and never carried there by default
func TestUnknownSourceWideningProbes(t *testing.T) {
	m := load(t)
	probes := []struct {
		owner platform.Distribution
		ann   map[string]string
		key   string
	}{
		{platform.GKE, map[string]string{"service.beta.kubernetes.io/azure-load-balancer-internal": "true", "networking.gke.io/internal-load-balancer-allow-global-access": "true"}, "networking.gke.io/internal-load-balancer-allow-global-access"},
		{platform.EKS, map[string]string{"service.beta.kubernetes.io/aws-load-balancer-scheme": "internal", "service.beta.kubernetes.io/aws-load-balancer-inbound-sg-rules-on-private-link-traffic": "off"}, "service.beta.kubernetes.io/aws-load-balancer-inbound-sg-rules-on-private-link-traffic"},
	}
	n := 0
	for _, pr := range probes {
		for _, to := range lbClouds {
			for _, choice := range []string{"", DropKeys, AsWritten} {
				var decs []Decision
				if choice != "" {
					decs = []Decision{{Feature: TargetAccessFeature + "Service/shop/web", Choose: choice}}
				}
				name := fmt.Sprintf("unknown to %s, %v, choice %q", to, pr.ann, choice)
				r, _, final := unknownRun(t, m, to, "Service", pr.ann, decs)
				n++
				if to != pr.owner {
					// another cloud's key does nothing on the target, so it's never carried
					if _, ok := final[pr.key]; ok && targetAccessCount(r) == 0 {
						t.Errorf("%s: %s carried with no decision", name, pr.key)
					}
					continue
				}
				if targetAccessCount(r) != 1 {
					t.Errorf("%s: %d target-access decisions, want one: %+v", name, targetAccessCount(r), r.Decisions)
				}
				_, kept := final[pr.key]
				if kept != (choice == AsWritten) {
					t.Errorf("%s: %s kept %t", name, pr.key, kept)
				}
				if b := builds(to, lbService{ann: final, comps: targetComponents[to]}); choice != AsWritten && b == builtPublic {
					t.Errorf("%s: public on the target: %v", name, final)
				}
			}
		}
	}
	t.Logf("%d probes", n)
}

// check that an Ingress whose target range key and other source ranges let in no address in common is a decision with no default, write-ranges writing the key's CIDRs and leave-out leaving it out
// today only EKS's own controller has an Ingress range key, so no foreign controller reaches it, the map here gives GKE's ingress-gce one, as a future catalog may
func TestUnknownSourceDisjointIngressRanges(t *testing.T) {
	m := load(t)
	gce := &m.For(platform.GKE).Translate.Ingress.Controllers[0]
	gce.Access = append(gce.Access, capability.AccessKey{Key: "networking.gke.io/example-source-ranges", Ranges: true, What: "lets in only these CIDRs"})
	ann := map[string]string{"alb.ingress.kubernetes.io/inbound-cidrs": "192.168.0.0/16", "networking.gke.io/example-source-ranges": "10.0.0.0/8"}
	for _, choice := range []string{"", WriteRanges, LeaveOut} {
		var decs []Decision
		if choice != "" {
			decs = []Decision{{Feature: TargetRangesFeature + "Ingress/shop/web", Choose: choice}}
		}
		r, p, final := unknownRun(t, m, platform.EKS, "Ingress", ann, decs)
		i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == TargetRangesFeature+"Ingress/shop/web" })
		if i < 0 {
			t.Fatalf("choice %q: no target-ranges decision: %+v", choice, r.Decisions)
		}
		if d := r.Decisions[i]; d.Default != "" || !slices.Equal(d.Options, []string{WriteRanges, LeaveOut}) {
			t.Errorf("choice %q: decision %+v, want no default", choice, d)
		}
		switch choice {
		case "":
			if len(r.Undecided()) == 0 {
				t.Errorf("waiting: nothing undecided")
			}
		case WriteRanges:
			if got := final["alb.ingress.kubernetes.io/inbound-cidrs"]; got != "192.168.0.0/16" {
				t.Errorf("write-ranges: inbound-cidrs %q", got)
			}
		case LeaveOut:
			if p == nil || !p.Delete {
				t.Errorf("leave-out: not left out")
			}
		}
	}
}

// check that the source ranges of a Service from an export that doesn't say its cloud are never empty when any reading narrows, so the Service needs no left-out branch
// over every pair of a field, Kubernetes' annotation and AKS's key, each unset, overlapping or apart, on every target
func TestUnknownRangesNeverEmpty(t *testing.T) {
	m := load(t)
	vals := [][]string{nil, {"10.0.0.0/8"}, {"10.1.0.0/16"}, {"192.168.0.0/16"}}
	n := 0
	for _, to := range lbClouds {
		tr := &translator{m: m, from: platform.Unknown, to: to, tgt: m.For(to)}
		for _, spec := range vals {
			for _, annot := range vals {
				for _, az := range vals {
					ann := map[string]string{}
					if annot != nil {
						ann["service.beta.kubernetes.io/load-balancer-source-ranges"] = annot[0]
					}
					if az != nil {
						ann["service.beta.kubernetes.io/azure-allowed-ip-ranges"] = az[0]
					}
					for _, tgt := range []map[string]string{nil, ann} {
						n++
						got, _ := tr.unknownRanges(spec, ann, tgt)
						// AKS's key left on an AKS target is read there, not here
						azRead := az != nil && (to != platform.AKS || tgt != nil)
						if (spec != nil || annot != nil || azRead) && len(got) == 0 {
							t.Errorf("to %s, spec %v, annotation %v, azure %v: no ranges", to, spec, annot, az)
						}
					}
				}
			}
		}
	}
	t.Logf("%d readings", n)
}

// check that an Ingress naming no class from an export that doesn't say its cloud is asked about on GKE, whose controller serves it public, where e87fda8a panicked naming the source
func TestUnknownSourceClasslessIngress(t *testing.T) {
	m := load(t)
	o := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata:\n  name: web\n  namespace: shop\nspec: {rules: [{http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]}")
	r, err := Translate([]*unstructured.Unstructured{o}, platform.Unknown, platform.GKE, m, nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(r.Decisions, func(d Decision) bool { return d.Feature == "ingress-exposure/shop/web" && d.Default == "" }) {
		t.Errorf("no ingress-exposure decision: %+v", r.Decisions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
