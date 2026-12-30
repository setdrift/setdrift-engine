// tests that an access key whose name looks like a secret, an annotation or an IngressClassParams field, shows as its stand-in in everything translate says, its decisions, notes, reasons, lost list and README

package translate

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// spoken gives back everything a translation says, the README it writes among it, and not the patches' ops, which carry the keys the target writes
func spoken(t *testing.T, r *Result) string {
	t.Helper()
	var why []string
	for _, p := range r.Patches {
		why = append(why, p.Why...)
	}
	b, err := json.Marshal(struct {
		D    []Decision
		N, Y []string
		L, W []Lost
	}{r.Decisions, r.Notes, why, r.Lost, r.Warnings})
	if err != nil {
		t.Fatal(err)
	}
	// invoking readme for the README written beside the patches, its defined in write.go
	return string(b) + readme(r)
}

// check that every text of a result has its keys hidden, however its written, and that a key's name alone hides it, not its platform's long name after a domain
func TestHideKeys(t *testing.T) {
	// a random-looking, made-up key part
	const tok = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
	// a key a table cell writes with an escape, one with a domain, a finalizer, a taint and a platform's own
	cell, secret, public := tok+"_a_", "shop.acme.com/"+tok, "vpc.amazonaws.com/PrivateIPv4Address"
	o := u(t, `{apiVersion: v1, kind: Pod, metadata: {name: web, finalizers: [`+tok+`f]}, spec: {tolerations: [{key: `+tok+`t}]}, data: {`+cell+`: a, `+secret+`: b, `+public+`: c}}`)
	line := strings.Join([]string{shellmd.TextCell(cell), secret, escape(secret), tok + "f", tok + "t", public}, " ")
	lost := func() []Lost { return []Lost{{What: line, Why: line, ToDo: line}} }
	r := &Result{Decisions: []Decision{{What: line}}, Patches: []Patch{{Why: []string{line}}}, Notes: []string{line}, Lost: lost(), Warnings: lost()}
	hideKeys(r, []*unstructured.Unstructured{o})
	l, w := r.Lost[0], r.Warnings[0]
	for i, text := range []string{r.Decisions[0].What, r.Patches[0].Why[0], r.Notes[0], l.What, l.Why, l.ToDo, w.What, w.Why, w.ToDo} {
		if strings.Contains(text, tok) || !strings.Contains(text, "redacted-key") || !strings.Contains(text, public) {
			t.Errorf("text %d: %s", i, text)
		}
	}
}

// check that each way an access key reaches a decision or a note, on its own, through an IngressGroup member or a backend Service, or as a params field, shows a secret-looking key as its stand-in
func TestAccessKeysHidden(t *testing.T) {
	// a random-looking, made-up key part, as #537 hides in the diff
	const tok = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	unread := "    alb.ingress.kubernetes.io/" + tok + ": \"on\""
	cases := []struct {
		name     string
		objs     func() []*unstructured.Unstructured
		from, to platform.Distribution
		src      Source
		want     string
		// edit changes the map, for a path no key in the tables is secret-looking enough to take
		edit func(m *capability.Map)
	}{
		{"Service", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing
    service.beta.kubernetes.io/aws-load-balancer-`+tok+`: "on"
spec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, ports: [{port: 80}]}`)}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key", nil},
		{"Ingress", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", unread, 1)), svcWith(t, "web", "{}")}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key", nil},
		{"params field", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, `{`+tok+`: on}`), u(t, strings.Replace(eksIngress, "%s", "", 1)), svcWith(t, "web", "{}")}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key", nil},
		{"backend Service", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", "", 1)), svcWith(t, "web", `{alb.ingress.kubernetes.io/`+tok+`: "on"}`)}
		}, platform.EKS, platform.GKE, Source{}, "Service web's redacted-key", nil},
		{"FrontendConfig field", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, gkeFrontendIngress), u(t, `{apiVersion: networking.gke.io/v1beta1, kind: FrontendConfig, metadata: {name: shop, namespace: shop}, spec: {redirectToHttps: {enabled: true}, `+tok+`: on}}`)}
		}, platform.GKE, platform.EKS, Source{}, "sets redacted-key", nil},
		{"IngressGroup member", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), groupIngress(t, "admin", unread), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		}, platform.EKS, platform.GKE, Source{}, "IngressGroup member shop/admin's redacted-key", nil},
		{"group lost on Auto Mode", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), groupIngress(t, "admin", unread), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		}, platform.EKS, platform.EKS, Source{Profile: auto, IngressesKnown: true}, "redacted-key", nil},
		{"source ranges", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop, annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing, service.beta.kubernetes.io/aws-load-balancer-`+tok+`: 203.0.113.0/24}}, spec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, ports: [{port: 80}]}}`)}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key, written", func(m *capability.Map) {
			lb := &m.For(platform.EKS).Translate.LoadBalancer
			lb.Access = append(lb.Access, capability.AccessKey{Key: "service.beta.kubernetes.io/aws-load-balancer-" + tok, Ranges: true})
		}},
		{"sign-in on a backend Service", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", "", 1)), svcWith(t, "web", `{alb.ingress.kubernetes.io/conditions.`+tok+`: "on"}`)}
		}, platform.EKS, platform.GKE, Source{}, "Service web's redacted-key routes only", func(m *capability.Map) {
			rs := m.For(platform.EKS).Translate.Ingress.Controllers
			for i := range rs {
				for j := range rs[i].Access {
					rs[i].Access[j].Service = rs[i].Access[j].Service || rs[i].Access[j].Prefix
				}
			}
		}},
		{"unread on Auto Mode", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", unread, 1)), svcWith(t, "web", "{}")}
		}, platform.EKS, platform.EKS, Source{Profile: auto, IngressesKnown: true}, "doesn't read: redacted-key restricts", func(m *capability.Map) {
			k := "alb.ingress.kubernetes.io/" + tok
			rs := m.For(platform.EKS).Translate.Ingress.Controllers
			for i := range rs {
				if rs[i].Ignores != nil {
					rs[i].Ignores.Annotations = append(rs[i].Ignores.Annotations, k)
				}
				rs[i].Access = append(slices.Clip(rs[i].Access), capability.AccessKey{Key: k, What: "restricts"})
			}
		}},
		{"known FrontendConfig field", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, gkeFrontendIngress), u(t, `{apiVersion: networking.gke.io/v1beta1, kind: FrontendConfig, metadata: {name: shop, namespace: shop}, spec: {redirectToHttps: {enabled: true}, `+tok+`: on}}`)}
		}, platform.GKE, platform.EKS, Source{}, "shop redacted-key is set", func(m *capability.Map) {
			for _, r := range m.For(platform.GKE).Translate.Ingress.Controllers {
				if r.FrontendConfig != nil {
					r.FrontendConfig.Settings[tok] = "is set"
				}
			}
		}},
		{"a cloud label removed", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, `{apiVersion: v1, kind: ServiceAccount, metadata: {name: web, namespace: shop, labels: {eks.amazonaws.com/`+tok+`: "on"}}}`)}
		}, platform.EKS, platform.GKE, Source{}, "label redacted-key removed", nil},
		{"a cloud label a selector keeps", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, `{apiVersion: v1, kind: Pod, metadata: {name: web, namespace: shop, labels: {eks.amazonaws.com/`+tok+`: "on"}}}`), u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop}, spec: {selector: {eks.amazonaws.com/`+tok+`: "on"}}}`)}
		}, platform.EKS, platform.GKE, Source{}, "selects on it", nil},
		{"a cloud finalizer", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, `{apiVersion: v1, kind: ServiceAccount, metadata: {name: web, namespace: shop, finalizers: [eks.amazonaws.com/`+tok+`]}}`)}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key", nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := load(t)
			if c.edit != nil {
				c.edit(m)
			}
			r, err := Translate(c.objs(), c.from, c.to, m, nil, c.src)
			if err != nil {
				t.Fatal(err)
			}
			if shown := spoken(t, r); strings.Contains(shown, tok) || !strings.Contains(shown, c.want) {
				t.Errorf("want %q and no key shown, got %s", c.want, shown)
			}
		})
	}
}

// check that two secret-looking keys stay apart, one stand-in each in the decision, the reasons and the README, and the same ones on every run
func TestAccessKeysNumbered(t *testing.T) {
	// two random-looking, made-up key parts
	const a, b = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd", "Wc7Np3Hb6YdZq8xT2vLm9Rk4"
	ann := func(sep string) string {
		return "alb.ingress.kubernetes.io/" + a + `: "on"` + sep + "alb.ingress.kubernetes.io/" + b + `: "on"`
	}
	for name, c := range map[string]struct{ ing, svc, want string }{
		"on the Ingress":         {"    " + ann("\n    "), "{}", "redacted-key is an annotation"},
		"on its backend Service": {"", "{" + ann(", ") + "}", "Service web's redacted-key is an annotation"},
	} {
		var first string
		for range 10 {
			r, err := Translate([]*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", c.ing, 1)), svcWith(t, "web", c.svc)}, platform.EKS, platform.GKE, load(t), nil, Source{})
			if err != nil {
				t.Fatal(err)
			}
			shown := spoken(t, r)
			if first == "" {
				first = shown
			}
			if shown != first || strings.Contains(shown, a) || strings.Contains(shown, b) || !strings.Contains(shown, c.want) || !strings.Contains(shown, "redacted-key-2") {
				t.Fatalf("%s: want two stand-ins, the same every run, got %s", name, shown)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
