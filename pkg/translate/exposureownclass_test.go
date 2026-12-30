// tests an Ingress moved to the IngressClass the target's own controller comes with, which no export holds, reads by that class's params, none, and that keep-source always has a way to keep it off the internet

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// ownClassIngress is an internal Ingress of cloud from with the Service it sends to, and the IngressClass of the export, if any
func ownClassIngress(t *testing.T, from platform.Distribution, extra string) []*unstructured.Unstructured {
	t.Helper()
	ing := "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: gce-internal}}\nspec: {defaultBackend: {service: {name: shop, port: {number: 80}}}}"
	if from == platform.AKS {
		ing = "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop}\nspec: {ingressClassName: azure-alb-internal, defaultBackend: {service: {name: shop, port: {number: 80}}}}"
	}
	docs := []string{"apiVersion: v1\nkind: Service\nmetadata: {name: shop, namespace: shop}\nspec: {type: ClusterIP, ports: [{port: 80}]}", ing}
	if extra != "" {
		docs = append(docs, extra)
	}
	var out []*unstructured.Unstructured
	for _, d := range docs {
		out = append(out, u(t, d))
	}
	return out
}

// check an internal GKE or AKS Ingress moved to EKS's alb class, on every variant, is written internal with nothing asked, as the class the Load Balancer Controller's chart makes loads no params
func TestExposureOwnIngressClass(t *testing.T) {
	t.Parallel()
	m := load(t)
	for _, from := range []platform.Distribution{platform.GKE, platform.AKS} {
		for _, v := range m.For(platform.EKS).VariantNames() {
			objs := ownClassIngress(t, from, "")
			r, err := Translate(objs, from, platform.EKS, m, nil, Source{ComponentsKnown: true, Profile: profile(t, "target:\n  platform: eks\n  variant: "+v+"\n")})
			if err != nil {
				t.Fatal(err)
			}
			if d := r.Undecided(); len(d) > 0 {
				t.Errorf("%s to %s: %+v", from, v, d)
			}
			out := rendered(t, objs[1], r)
			if cls, _, _ := unstructured.NestedString(out.Object, "spec", "ingressClassName"); cls != "alb" || out.GetAnnotations()["alb.ingress.kubernetes.io/scheme"] != "internal" {
				t.Errorf("%s to %s: %v", from, v, out.Object)
			}
		}
	}
}

// check a public alb Ingress whose IngressClass isn't in the export, within EKS to each variant, is read public on the source by the same class the target reads, so nothing is asked and it stays public
// the round 7 review's regression, where only the target took alb as loading no params, so it asked and keep-source made it internal
func TestExposureOwnIngressClassWithinEKS(t *testing.T) {
	t.Parallel()
	m := load(t)
	for _, scheme := range []string{"internet-facing", "internal"} {
		for _, v := range m.For(platform.EKS).VariantNames() {
			ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: "+scheme+"}}\nspec: {ingressClassName: alb, defaultBackend: {service: {name: shop, port: {number: 80}}}}")
			for _, prof := range []string{"", "objects:\n  Ingress/shop/shop:\n    set:\n      metadata.labels.team: shop\n"} {
				src := Source{ComponentsKnown: true, Profile: profile(t, "target:\n  platform: eks\n  variant: "+v+"\n"+prof)}
				r, err := Translate([]*unstructured.Unstructured{ing}, platform.EKS, platform.EKS, m, nil, src)
				if err != nil {
					t.Fatal(err)
				}
				if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }) {
					t.Errorf("%s to %s %q: %+v", scheme, v, prof, r.Decisions)
				}
				if got := rendered(t, ing, r).GetAnnotations()["alb.ingress.kubernetes.io/scheme"]; got != scheme {
					t.Errorf("%s to %s %q: written %s", scheme, v, prof, got)
				}
			}
		}
	}
}

// check an internal Ingress made public on EKS standard asks nothing, the source proving it internal: it's built internal when the target profile's set is what did it, left out when only the export's objects keep it unreadable, and stopped naming the profile when the profile's own class can't be read
// so no private Ingress is ever made public, and none is left with only a public way through
func TestExposureOwnIngressClassKeep(t *testing.T) {
	t.Parallel()
	const feature = "exposure-override/Ingress/shop/shop"
	params := "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: alb}\nspec: {controller: ingress.k8s.aws/alb, parameters: {apiGroup: elbv2.k8s.aws, kind: IngressClassParams, name: shared}}"
	for _, tc := range []struct {
		name, prof, extra string
		// kept says it's built internal, else it's left out
		kept bool
	}{
		{"a profile set", "objects:\n  Ingress/shop/shop:\n    set:\n      metadata.annotations.alb.ingress.kubernetes.io/scheme: internet-facing\n", "", true},
		{"the export's class naming params it doesn't hold", "", params, false},
	} {
		for _, from := range []platform.Distribution{platform.GKE, platform.AKS} {
			objs := ownClassIngress(t, from, tc.extra)
			src := Source{ComponentsKnown: true, Profile: profile(t, "target:\n  platform: eks\n  variant: standard\n"+tc.prof)}
			r, err := keptInternal(t, objs, from, platform.EKS, src, feature)
			if err != nil {
				t.Fatal(err)
			}
			if d := r.Undecided(); len(d) != 0 {
				t.Fatalf("%s from %s: %+v", tc.name, from, d)
			}
			p := patchFor(r, "Ingress", "shop")
			switch {
			case p == nil:
				t.Fatalf("%s from %s: no patch", tc.name, from)
			case tc.kept:
				if out := rendered(t, objs[1], r); p.Delete || out.GetAnnotations()["alb.ingress.kubernetes.io/scheme"] != "internal" || !slices.ContainsFunc(p.Why, func(w string) bool { return strings.Contains(w, "kept internal on EKS") }) {
					t.Errorf("%s from %s: %+v", tc.name, from, p)
				}
			case !p.Delete || !slices.ContainsFunc(p.Why, func(w string) bool { return strings.Contains(w, "stays off the internet") }):
				t.Errorf("%s from %s: %+v", tc.name, from, p)
			}
		}
	}
	// a class the profile names isn't the target's own, so the internal setting can't be read either, and the stop says to take it out of the profile, which is there to take out
	objs := ownClassIngress(t, platform.GKE, "")
	src := Source{ComponentsKnown: true, Profile: profile(t, "target:\n  platform: eks\n  variant: standard\n  ingress:\n    className: acme-alb\n")}
	if _, err := keptInternal(t, objs, platform.GKE, platform.EKS, src, feature); err == nil || !strings.Contains(err.Error(), "take the setting out of the target profile") {
		t.Errorf("profile class: %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
