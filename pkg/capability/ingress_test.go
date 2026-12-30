// tests that every Ingress controller a platform owns has a rule for its exposure, so a new controller is never read by a guess

package capability

import (
	"slices"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// check that every IngressClass controller a platform's markers own resolves to a reader with a rule SetDrift has, and that every reader names one
func TestIngressControllersRead(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	rules := []string{ReadsLBC, ReadsAGIC, ReadsAppRouting, ReadsClass}
	for _, p := range m.Platforms {
		for _, ctl := range p.Markers.IngressControllers {
			// a controller that serves only its own class names, like AGIC, is tried under its first
			name := "shop"
			for _, r := range p.Translate.Ingress.Controllers {
				if r.Controller == ctl && r.OnlyClasses {
					name = r.Classes[0]
				}
			}
			cls := map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "IngressClass", "metadata": map[string]any{"name": name}, "spec": map[string]any{"controller": ctl}}
			ing := map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{"ingressClassName": name}}
			s := m.IngressServedBy(ing, "", NewIngressFacts([]map[string]any{cls, ing}))
			if s == nil || s.Reader == nil || s.Platform != p.Distribution {
				t.Errorf("%s's controller %s has no reader: %+v", p.Name, ctl, s)
			}
		}
		for _, r := range p.Translate.Ingress.Controllers {
			if !slices.Contains(rules, r.Reads) {
				t.Errorf("%s's reader %q reads %q, not a rule SetDrift has", p.Name, r.Controller, r.Reads)
			}
		}
	}
}

// check that a class-less Ingress belongs to its source's own controller only where that controller serves one, ingress-gce, and to nothing with no source
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L331-L354
func TestClasslessServedBy(t *testing.T) {
	m, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	ing := map[string]any{"metadata": map[string]any{"name": "web", "namespace": "shop"}, "spec": map[string]any{}}
	for _, c := range []struct {
		src  string
		want bool
	}{{"gke", true}, {"eks", false}, {"aks", false}, {"", false}} {
		s := m.IngressServedBy(ing, platform.Distribution(c.src), nil)
		if (s != nil) != c.want {
			t.Errorf("%q: served %+v, want %v", c.src, s, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
