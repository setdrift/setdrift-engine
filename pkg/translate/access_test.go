// tests that who a load balancer or Ingress lets in, and whether it refuses plain HTTP, is carried over or asked about, never dropped as a setting

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// decisionOf gives back the decision of a feature, nil when the translation asked none
func decisionOf(r *Result, feature string) *Decision {
	i := slices.IndexFunc(r.Decisions, func(d Decision) bool { return d.Feature == feature })
	if i < 0 {
		return nil
	}
	return &r.Decisions[i]
}

// check that source ranges in the annotation, or another cloud's range key, go in spec.loadBalancerSourceRanges, the field EKS Auto Mode reads, P1-AWSLB-01 and AKS-1
func TestSourceRangesToSpec(t *testing.T) {
	for _, c := range []struct {
		name     string
		from, to platform.Distribution
		ann      string
	}{
		{"generic annotation", platform.GKE, platform.EKS, `service.beta.kubernetes.io/load-balancer-source-ranges: "203.0.113.0/24, 198.51.100.0/24"`},
		{"azure allowed ranges", platform.AKS, platform.EKS, `service.beta.kubernetes.io/azure-allowed-ip-ranges: "203.0.113.0/24,198.51.100.0/24"`},
		{"azure allowed ranges to gke", platform.AKS, platform.GKE, `service.beta.kubernetes.io/azure-allowed-ip-ranges: "203.0.113.0/24,198.51.100.0/24"`},
	} {
		svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    `+c.ann+`
spec: {type: LoadBalancer, ports: [{port: 443}]}`)
		r, err := Translate([]*unstructured.Unstructured{svc}, c.from, c.to, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		p := patchFor(r, "Service", "web")
		op := opAt(p, "/spec/loadBalancerSourceRanges")
		if op == nil {
			t.Fatalf("%s: no source ranges written: %+v", c.name, p)
		}
		got, _ := op.Value.([]any)
		if len(got) != 2 || got[0] != "198.51.100.0/24" || got[1] != "203.0.113.0/24" {
			t.Errorf("%s: ranges %v", c.name, op.Value)
		}
		if decisionOf(r, "service-access/shop/web") != nil {
			t.Errorf("%s: ranges have an equivalent, nothing to ask: %+v", c.name, r.Decisions)
		}
	}
}

// check that source ranges moving to AKS keep the VNet out by default, and with-network lets it in, AKS-4
func TestRangesOnlyOnAKS(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}
spec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, loadBalancerSourceRanges: [10.1.0.0/24], ports: [{port: 443}]}`)
	const key = "/metadata/annotations/service.beta.kubernetes.io~1azure-deny-all-except-load-balancer-source-ranges"
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	d := decisionOf(r, "source-ranges/shop/web")
	if d == nil || d.Default != RangesOnly {
		t.Fatalf("no ranges-only decision: %+v", r.Decisions)
	}
	if op := opAt(patchFor(r, "Service", "web"), key); op == nil || op.Value != "true" {
		t.Errorf("deny-all-except not written by default: %+v", patchFor(r, "Service", "web"))
	}
	r, err = Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "source-ranges/shop/web", Choose: WithNetwork}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if opAt(patchFor(r, "Service", "web"), key) != nil {
		t.Errorf("with-network still writes deny-all-except")
	}
}

// check that an access control with no equivalent is a decision, with no default for a public source and internal for an internal one, and external offered only for a public source, P1-AWSLB-05
func TestServiceAccessAsked(t *testing.T) {
	for _, c := range []struct {
		scheme string
		opts   []string
	}{
		{"internet-facing", []string{Internal, External, LeaveOut}},
		{"internal", []string{Internal, LeaveOut}},
	} {
		svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: `+c.scheme+`
    service.beta.kubernetes.io/aws-load-balancer-security-groups: sg-0123
spec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, ports: [{port: 80}]}`)
		r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "service-access/shop/web")
		def := ""
		if c.scheme == "internal" {
			def = Internal
		}
		if d == nil || d.Default != def || !slices.Equal(d.Options, c.opts) || !strings.Contains(d.What, "security-groups") {
			t.Fatalf("%s: decision %+v", c.scheme, d)
		}
		// until chosen its read on as internal on GKE, the translation held
		if op := opAt(patchFor(r, "Service", "web"), "/metadata/annotations/networking.gke.io~1load-balancer-type"); op == nil || op.Value != "Internal" {
			t.Errorf("%s: not internal by default: %+v", c.scheme, patchFor(r, "Service", "web"))
		}
		if strings.Contains(strings.Join(r.Notes, " "), "aws-load-balancer-security-groups") {
			t.Errorf("%s: the security groups are said as a dropped setting: %v", c.scheme, r.Notes)
		}
	}
}

// check that a load balancer annotation SetDrift doesn't know is asked about like an access control, it may narrow who connects
func TestUnreadKeyAsked(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing
    service.beta.kubernetes.io/aws-load-balancer-zz-new-spelling: "on"
spec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, ports: [{port: 80}]}`)
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "service-access/shop/web"); d == nil || !strings.Contains(d.What, "zz-new-spelling") {
		t.Errorf("not asked: %+v", r.Decisions)
	}
}

// check that a Service whose every port was TLS on the source asks on a target that can't terminate TLS, leave-out by default
func TestServiceTLSAsked(t *testing.T) {
	svc := u(t, `
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: shop
  annotations:
    service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing
    service.beta.kubernetes.io/aws-load-balancer-ssl-cert: arn:aws:acm:us-east-2:111122223333:certificate/abc
spec: {type: LoadBalancer, loadBalancerClass: service.k8s.aws/nlb, ports: [{port: 443}]}`)
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	// neither answer keeps what the source built, so there's no default
	if d := decisionOf(r, "https-only/Service/shop/web"); d == nil || d.Default != "" || d.Choose != "" {
		t.Fatalf("decision %+v", r.Decisions)
	}
	r, err = Translate([]*unstructured.Unstructured{svc}, platform.EKS, platform.GKE, load(t), []Decision{{Feature: "https-only/Service/shop/web", Choose: LeaveOut}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Service", "web"); p == nil || !p.Delete || !strings.HasPrefix(p.Why[len(p.Why)-1], "left out, as decided: ") {
		t.Errorf("not left out as decided: %+v", p)
	}
}

// an EKS Ingress, its class and its ClusterIP backend Service
const eksIngress = `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  namespace: shop
  annotations:
    alb.ingress.kubernetes.io/scheme: internet-facing
%s
spec:
  ingressClassName: alb
  rules: [{host: shop.acme.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]`

// check that an ALB Ingress's inbound CIDRs and WAF are asked about on a target with no key for them, with no default for a public one, and the auth on its backend Service counts, P1-AWSLB-04 and 05
func TestIngressAccessAsked(t *testing.T) {
	cls := u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`)
	for _, c := range []struct{ name, ing, svcAnn, want string }{
		{"inbound cidrs", "    alb.ingress.kubernetes.io/inbound-cidrs: 203.0.113.0/24", "", "203.0.113.0/24"},
		{"waf", "    alb.ingress.kubernetes.io/wafv2-acl-arn: arn:aws:wafv2:us-east-2:111122223333:regional/webacl/shop/abc", "", "wafv2-acl-arn"},
		{"auth on the Service", "", `{alb.ingress.kubernetes.io/auth-type: oidc}`, "auth-type"},
	} {
		ing := u(t, strings.Replace(eksIngress, "%s", c.ing, 1))
		svc := u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop, annotations: `+orEmpty(c.svcAnn)+`}, spec: {ports: [{port: 80}]}}`)
		r, err := Translate([]*unstructured.Unstructured{cls, ing, svc}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if d == nil || d.Default != "" || !strings.Contains(d.What, c.want) {
			t.Fatalf("%s: decision %+v", c.name, r.Decisions)
		}
		if op := opAt(patchFor(r, "Ingress", "web"), "/metadata/annotations/kubernetes.io~1ingress.class"); op == nil || op.Value != "gce-internal" {
			t.Errorf("%s: not internal by default: %+v", c.name, patchFor(r, "Ingress", "web"))
		}
	}
}

// orEmpty gives back a YAML flow map, an empty one for none
func orEmpty(s string) string {
	if s == "" {
		return "{}"
	}
	return s
}

// check that a GKE Ingress behind Cloud Armor through its backend's BackendConfig is asked about, GKE-1
func TestBackendConfigAccessAsked(t *testing.T) {
	ing := u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}
spec:
  rules: [{host: shop.acme.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]`)
	svc := u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop, annotations: {cloud.google.com/backend-config: '{"default":"armor"}'}}, spec: {type: NodePort, ports: [{port: 80}]}}`)
	bc := u(t, `{apiVersion: cloud.google.com/v1, kind: BackendConfig, metadata: {name: armor, namespace: shop}, spec: {securityPolicy: {name: allow-office}}}`)
	r, err := Translate([]*unstructured.Unstructured{ing, svc, bc}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "Cloud Armor") {
		t.Fatalf("decision %+v", r.Decisions)
	}
	if op := opAt(patchFor(r, "Ingress", "web"), "/metadata/annotations/alb.ingress.kubernetes.io~1scheme"); op == nil || op.Value != "internal" {
		t.Errorf("not internal by default: %+v", patchFor(r, "Ingress", "web"))
	}
}

// check that an HTTPS-only GKE Ingress is HTTPS-only on EKS, and asked about on AKS, whose Ingress has no key for it, GKE-2
func TestHTTPSOnlyIngress(t *testing.T) {
	ing := u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce, kubernetes.io/ingress.allow-http: "False"}}
spec:
  tls: [{secretName: shop-tls}]
  rules: [{host: shop.acme.com}]`)
	r, err := Translate([]*unstructured.Unstructured{ing}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if op := opAt(patchFor(r, "Ingress", "web"), "/metadata/annotations/alb.ingress.kubernetes.io~1listen-ports"); op == nil || op.Value != `[{"HTTPS":443}]` {
		t.Errorf("not HTTPS only on EKS: %+v", patchFor(r, "Ingress", "web"))
	}
	// answered external, the add-on's on, and equivalent for AKS's public-only Ingress, so HTTPS is what's left to ask
	pub := []Decision{{Feature: "ingress-exposure/shop/web", Choose: External}}
	r, err = Translate([]*unstructured.Unstructured{ing}, platform.GKE, platform.AKS, load(t), pub, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "https-only/Ingress/shop/web"); d == nil || d.Default != "" || d.Choose != "" {
		t.Fatalf("not asked on AKS with no default: %+v", r.Decisions)
	}
	r, err = Translate([]*unstructured.Unstructured{ing}, platform.GKE, platform.AKS, load(t), append(pub, Decision{Feature: "https-only/Ingress/shop/web", Choose: LeaveOut}), Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "Ingress", "web"); p == nil || !p.Delete {
		t.Errorf("not left out as decided: %+v", p)
	}
	// allow-http true, or a value ingress-gce can't parse, serves plain HTTP, so nothing changes
	for _, v := range []string{"true", "nope"} {
		o := ing.DeepCopy()
		o.SetAnnotations(map[string]string{"kubernetes.io/ingress.class": "gce", "kubernetes.io/ingress.allow-http": v})
		r, err := Translate([]*unstructured.Unstructured{o}, platform.GKE, platform.EKS, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if opAt(patchFor(r, "Ingress", "web"), "/metadata/annotations/alb.ingress.kubernetes.io~1listen-ports") != nil {
			t.Errorf("allow-http %s: written HTTPS only", v)
		}
	}
}

// check that an AGIC Ingress moving to EKS Auto Mode gets ip targets, its backend protocol and health check path, its redirect, and the IngressClass and IngressClassParams Auto Mode needs, P1-AWSLB-07 and AKS-6
func TestAGICToAutoMode(t *testing.T) {
	ing := u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: web
  namespace: shop
  annotations:
    kubernetes.io/ingress.class: azure/application-gateway
    appgw.ingress.kubernetes.io/backend-protocol: https
    appgw.ingress.kubernetes.io/health-probe-path: /healthz
    appgw.ingress.kubernetes.io/ssl-redirect: "true"
spec:
  rules: [{host: shop.acme.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 443}}}}]}}]`)
	svc := u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop}, spec: {ports: [{port: 443}]}}`)
	// the controller-wide private IP setting isn't in the export, answered external
	pub := []Decision{{Feature: "ingress-class/azure/application-gateway", Choose: External}}
	r, err := Translate([]*unstructured.Unstructured{ing, svc}, platform.AKS, platform.EKS, load(t), pub, Source{})
	if err != nil {
		t.Fatal(err)
	}
	p := patchFor(r, "Ingress", "web")
	for k, v := range map[string]string{
		"target-type":      "ip",
		"backend-protocol": "HTTPS",
		"healthcheck-path": "/healthz",
		"ssl-redirect":     "443",
		"listen-ports":     `[{"HTTP":80},{"HTTPS":443}]`,
	} {
		if op := opAt(p, "/metadata/annotations/alb.ingress.kubernetes.io~1"+k); op == nil || op.Value != v {
			t.Errorf("%s not %s: %+v", k, v, p.Ops)
		}
	}
	var kinds []string
	for _, a := range r.Added {
		kinds = append(kinds, a.GetKind()+"/"+a.GetName())
	}
	if !slices.Contains(kinds, "IngressClass/alb") || !slices.Contains(kinds, "IngressClassParams/alb") {
		t.Errorf("Auto Mode's class not written: %v", kinds)
	}
	// a standard cluster's Load Balancer Controller brings its own class
	r, err = Translate([]*unstructured.Unstructured{ing, svc}, platform.AKS, platform.EKS, load(t), pub, Source{Profile: &targetprofile.Profile{Target: targetprofile.Target{Platform: "eks", Variant: "standard"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Added) != 0 {
		t.Errorf("standard got a class written: %v", r.Added)
	}
}

// check that an AKS Pod template pinned to Windows with enable-default-deny gets a NetworkPolicy denying its traffic by default, and none with accept-unenforced, AKS-3
func TestDefaultDenyPolicy(t *testing.T) {
	dep := u(t, `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web, kubernetes.azure.com/enable-default-deny: "true"}}
    spec: {containers: [{name: web, image: nginx}], nodeSelector: {kubernetes.io/os: windows}}`)
	r, err := Translate([]*unstructured.Unstructured{dep}, platform.AKS, platform.EKS, load(t), nil, Source{Nodes: swiftAll})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "default-deny/Deployment/shop/web"); d == nil || d.Default != Equivalent {
		t.Fatalf("decision %+v", r.Decisions)
	}
	i := slices.IndexFunc(r.Added, func(a *unstructured.Unstructured) bool { return a.GetKind() == "NetworkPolicy" })
	if i < 0 {
		t.Fatalf("no NetworkPolicy: %v", r.Added)
	}
	np := r.Added[i]
	sel, _, _ := unstructured.NestedStringMap(np.Object, "spec", "podSelector", "matchLabels")
	types, _, _ := unstructured.NestedStringSlice(np.Object, "spec", "policyTypes")
	if np.GetNamespace() != "shop" || len(sel) != 2 || sel["app"] != "web" || !slices.Equal(types, []string{"Ingress", "Egress"}) {
		t.Errorf("policy %v", np.Object)
	}
	r, err = Translate([]*unstructured.Unstructured{dep}, platform.AKS, platform.EKS, load(t), []Decision{{Feature: "default-deny/Deployment/shop/web", Choose: AcceptUnenforced}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(r.Added, func(a *unstructured.Unstructured) bool { return a.GetKind() == "NetworkPolicy" }) {
		t.Errorf("accept-unenforced wrote a policy")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
