// tests a Why says "as decided" only where a person chose, and --mode target-defaults names each public load balancer it makes internal

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check an Ingress Auto Mode's controller reads less of is left out by default with a Why saying so, and as decided once a person chooses it
func TestWhyDefaultNotDecided(t *testing.T) {
	t.Parallel()
	m := load(t)
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	objs := []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", "    alb.ingress.kubernetes.io/dry-run-plan: \"true\"", 1)), svcWith(t, "web", "{}")}
	const feature = "ingress-access/shop/web"
	for _, c := range []struct {
		earlier []Decision
		want    string
	}{
		{nil, "left out by default (change it in " + DecisionsFile + "): "},
		{[]Decision{{Feature: feature, Choose: LeaveOut}}, "left out, as decided: "},
	} {
		r, err := Translate(objs, platform.EKS, platform.EKS, m, c.earlier, Source{Profile: auto})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Ingress", "web")
		if p == nil || !p.Delete || !strings.HasPrefix(p.Why[len(p.Why)-1], c.want) {
			t.Errorf("%v: %+v", c.earlier, p)
		}
	}
}

// check --mode target-defaults names in the notes a public Service or Ingress it makes internal, the target's default, and says nothing in match mode, which keeps them public
func TestTargetDefaultsNamesInternal(t *testing.T) {
	t.Parallel()
	m := load(t)
	public := u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: web, namespace: shop}\nspec: {type: LoadBalancer, ports: [{port: 80}]}")
	ing := u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: shop, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}\nspec: {rules: [{host: shop.acme.com}]}")
	external := []Decision{{Feature: "ingress-exposure/shop/shop", Choose: External}}
	for _, c := range []struct {
		mode, want string
	}{
		{ModeTargetDefaults, "Service shop/web is public on the source and internal on EKS"},
		{ModeTargetDefaults, "Ingress shop/shop is public on the source and internal on EKS"},
		{ModeMatch, ""},
	} {
		objs, from := []*unstructured.Unstructured{public}, platform.AKS
		if strings.HasPrefix(c.want, "Ingress") || c.want == "" {
			objs, from = append(objs, ing), platform.GKE
		}
		r, err := Translate(objs, from, platform.EKS, m, external, Source{Mode: c.mode})
		if err != nil {
			t.Fatal(err)
		}
		if got := notes(r); c.want != "" && !strings.Contains(got, c.want) || c.want == "" && strings.Contains(got, "public on the source and internal") {
			t.Errorf("mode %q: notes\n%s", c.mode, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
