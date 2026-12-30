// tests that an access key whose name looks like a secret, an annotation or an IngressClassParams field, shows as its stand-in in what translate asks and notes

package translate

import (
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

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
		}, platform.EKS, platform.GKE, Source{}, "redacted-key"},
		{"Ingress", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", unread, 1)), svcWith(t, "web", "{}")}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key"},
		{"params field", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, `{`+tok+`: on}`), u(t, strings.Replace(eksIngress, "%s", "", 1)), svcWith(t, "web", "{}")}
		}, platform.EKS, platform.GKE, Source{}, "redacted-key"},
		{"backend Service", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", "", 1)), svcWith(t, "web", `{alb.ingress.kubernetes.io/`+tok+`: "on"}`)}
		}, platform.EKS, platform.GKE, Source{}, "Service web's redacted-key"},
		{"FrontendConfig field", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, gkeFrontendIngress), u(t, `{apiVersion: networking.gke.io/v1beta1, kind: FrontendConfig, metadata: {name: shop, namespace: shop}, spec: {redirectToHttps: {enabled: true}, `+tok+`: on}}`)}
		}, platform.GKE, platform.EKS, Source{}, "sets redacted-key"},
		{"IngressGroup member", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), groupIngress(t, "admin", unread), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		}, platform.EKS, platform.GKE, Source{}, "IngressGroup member shop/admin's redacted-key"},
		{"group lost on Auto Mode", func() []*unstructured.Unstructured {
			return []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), groupIngress(t, "admin", unread), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		}, platform.EKS, platform.EKS, Source{Profile: auto, IngressesKnown: true}, "redacted-key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, err := Translate(c.objs(), c.from, c.to, load(t), nil, c.src)
			if err != nil {
				t.Fatal(err)
			}
			// the decisions and notes are what translate shows, the patches only carry what the target writes
			shown, err := json.Marshal(struct {
				D []Decision
				N []string
			}{r.Decisions, r.Notes})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(shown), tok) || !strings.Contains(string(shown), c.want) {
				t.Errorf("want %q and no key shown, got %s", c.want, shown)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
