// tests what the second review of the network decisions found: sign-in per rule, what an IngressGroup shares, params and BackendConfigs the export doesn't hold, annotations SetDrift doesn't know, Auto Mode's reader and RuntimeClass placement

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// an ALB Ingress of class alb with two rules, to Services admin and web
const twoRuleIngress = `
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
  rules:
    - host: admin.shop.acme.com
      http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: admin, port: {number: 80}}}}]}
    - host: shop.acme.com
      http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}`

// albClass is the Load Balancer Controller's IngressClass alb with no params
const albClass = `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`

// svcWith gives back Service name in shop with the annotations, a YAML flow map
func svcWith(t *testing.T, name, ann string) *unstructured.Unstructured {
	return u(t, `{apiVersion: v1, kind: Service, metadata: {name: `+name+`, namespace: shop, annotations: `+ann+`}, spec: {ports: [{port: 80}]}}`)
}

// check that a sign-in a rule's Service sets counts for that rule, whatever another rule's Service says, and that a Service's none opens only its own rule, second review item 1
func TestServiceAuthPerRule(t *testing.T) {
	for _, c := range []struct {
		name, ing, admin, web string
		ask                   bool
	}{
		{"admin signs in, web says none", "", `{alb.ingress.kubernetes.io/auth-type: cognito}`, `{alb.ingress.kubernetes.io/auth-type: none}`, true},
		{"the Ingress signs in, one Service says none", "    alb.ingress.kubernetes.io/auth-type: oidc", `{alb.ingress.kubernetes.io/auth-type: none}`, `{}`, true},
		{"the Ingress signs in, every Service says none", "    alb.ingress.kubernetes.io/auth-type: oidc", `{alb.ingress.kubernetes.io/auth-type: none}`, `{alb.ingress.kubernetes.io/auth-type: none}`, false},
		{"a Service's other alb keys don't count", "", `{alb.ingress.kubernetes.io/inbound-cidrs: 203.0.113.0/24}`, `{}`, false},
	} {
		ing := u(t, strings.Replace(twoRuleIngress, "%s", c.ing, 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, albClass), ing, svcWith(t, "admin", c.admin), svcWith(t, "web", c.web)}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "ingress-access/shop/web"); (d != nil) != c.ask {
			t.Errorf("%s: asked %v, want %v: %+v", c.name, d != nil, c.ask, d)
		}
	}
}

// groupIngress gives back an ALB Ingress of group shop, name and annotations, a YAML block indented four spaces
func groupIngress(t *testing.T, name, ann string) *unstructured.Unstructured {
	return u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: `+name+`
  namespace: shop
  annotations:
    alb.ingress.kubernetes.io/scheme: internet-facing
    alb.ingress.kubernetes.io/group.name: shop
`+ann+`
spec:
  ingressClassName: alb
  rules: [{host: `+name+`.shop.acme.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: `+name+`, port: {number: 80}}}}]}}]`)
}

// check that what one member of an IngressGroup sets for the shared load balancer counts for every member, its WAF, its ranges and its redirect, while its own sign-in doesn't, second review item 2
func TestIngressGroupShared(t *testing.T) {
	plain := groupIngress(t, "web", "")
	for _, c := range []struct{ name, other, want string }{
		{"waf", "    alb.ingress.kubernetes.io/wafv2-acl-arn: arn:aws:wafv2:us-east-2:111122223333:regional/webacl/shop/abc", "wafv2-acl-arn"},
		{"conflicting ranges", "    alb.ingress.kubernetes.io/inbound-cidrs: 203.0.113.0/24", "differ across"},
	} {
		objs := []*unstructured.Unstructured{u(t, albClass), plain, groupIngress(t, "admin", c.other), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		if c.name == "conflicting ranges" {
			objs[1] = groupIngress(t, "web", "    alb.ingress.kubernetes.io/inbound-cidrs: 198.51.100.0/24")
		}
		r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, c.want) {
			t.Errorf("%s: web not asked: %+v", c.name, r.Decisions)
		}
	}
	// the same ranges on one member only are the group's, written on EKS for every member
	r, err := Translate([]*unstructured.Unstructured{u(t, albClass), plain, groupIngress(t, "admin", "    alb.ingress.kubernetes.io/inbound-cidrs: 203.0.113.0/24")}, platform.EKS, platform.AKS, load(t), []Decision{{Feature: "ingress/shop/web", Choose: Equivalent}, {Feature: "ingress/shop/admin", Choose: Equivalent}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "203.0.113.0/24") {
		t.Errorf("group ranges not carried to web: %+v", r.Decisions)
	}
	// another member's sign-in is its own rules'
	r, err = Translate([]*unstructured.Unstructured{u(t, albClass), plain, groupIngress(t, "admin", "    alb.ingress.kubernetes.io/auth-type: cognito"), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d != nil {
		t.Errorf("another member's sign-in asked for web: %+v", d)
	}
	// another member's ssl-redirect redirects the whole group
	r, err = Translate([]*unstructured.Unstructured{u(t, albClass), plain, groupIngress(t, "admin", "    alb.ingress.kubernetes.io/ssl-redirect: \"443\"")}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if op := opAt(patchFor(r, "Ingress", "web"), "/metadata/annotations/kubernetes.io~1ingress.allow-http"); op == nil || op.Value != "false" {
		t.Errorf("group redirect not carried to web: %+v", patchFor(r, "Ingress", "web"))
	}
}

// check that IngressClassParams the export doesn't hold, a BackendConfig it doesn't hold and a backend-config that doesn't parse are each asked about, second review item 3
func TestUnreadObjectsAsked(t *testing.T) {
	// the class names params, which an export with -n leaves out
	ing := u(t, strings.Replace(eksIngress, "%s", "", 1))
	r, err := Translate([]*unstructured.Unstructured{u(t, lbcParamsClass), ing}, platform.EKS, platform.GKE, load(t), []Decision{{Feature: capability.IngressGroupFeature + "shop/web", Choose: External}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "IngressClassParams") {
		t.Errorf("missing params not asked about access: %+v", r.Decisions)
	}
	if d := decisionOf(r, "https-only/Ingress/shop/web"); d == nil || d.Default != Equivalent {
		t.Errorf("missing params not asked about HTTPS: %+v", r.Decisions)
	}
	gke := u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}
spec:
  rules: [{host: shop.acme.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]`)
	for _, c := range []struct{ name, ann, want string }{
		{"missing BackendConfig", `'{"default":"armor"}'`, "BackendConfig armor"},
		{"unparsed reference", `'armor'`, "doesn't parse"},
	} {
		svc := u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop, annotations: {cloud.google.com/backend-config: `+c.ann+`}}, spec: {type: NodePort, ports: [{port: 80}]}}`)
		r, err := Translate([]*unstructured.Unstructured{gke, svc}, platform.GKE, platform.EKS, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, c.want) {
			t.Errorf("%s: not asked: %+v", c.name, r.Decisions)
		}
	}
}

// check that an alb.ingress.kubernetes.io annotation SetDrift doesn't know is asked about as an access control, and a known setting isn't, second review item 4
func TestUnknownIngressAnnotationAsked(t *testing.T) {
	for _, c := range []struct {
		ann string
		ask bool
	}{
		{"    alb.ingress.kubernetes.io/zz-new-allowlist: 203.0.113.0/24", true},
		{"    alb.ingress.kubernetes.io/healthcheck-port: \"8080\"", false},
		{"    alb.ingress.kubernetes.io/listener-attributes.HTTPS-443: routing.http.response.server.enabled=false", false},
	} {
		ing := u(t, strings.Replace(eksIngress, "%s", c.ann, 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, albClass), ing, svcWith(t, "web", "{}")}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "ingress-access/shop/web"); (d != nil) != c.ask {
			t.Errorf("%s: asked %v, want %v: %+v", c.ann, d != nil, c.ask, d)
		}
	}
}

// check that Auto Mode's reader is the Load Balancer Controller's less what AWS's table says it doesn't read and with its renamed params, and that moving within EKS to Auto Mode asks for each, second review item 5
func TestAutoModeReaderDerived(t *testing.T) {
	m := load(t)
	eks := m.For(platform.EKS)
	var auto *capability.IngressReader
	for i := range eks.Translate.Ingress.Controllers {
		if eks.Translate.Ingress.Controllers[i].Controller == "eks.amazonaws.com/alb" {
			auto = &eks.Translate.Ingress.Controllers[i]
		}
	}
	if auto == nil {
		t.Fatal("no Auto Mode reader")
	}
	if capability.IsAccessKey(auto.Access, "alb.ingress.kubernetes.io/waf-acl-id") || !capability.IsAccessKey(auto.Access, "alb.ingress.kubernetes.io/wafv2-acl-arn") {
		t.Errorf("access %+v", auto.Access)
	}
	if !slices.ContainsFunc(auto.Access, func(a capability.AccessKey) bool { return a.Params == "prefixListsIDs" }) || slices.ContainsFunc(auto.Access, func(a capability.AccessKey) bool { return a.Params == "PrefixListsIDs" || a.Params == "wafv2AclArn" }) {
		t.Errorf("params access %+v", auto.Access)
	}
	if !slices.ContainsFunc(auto.HTTPS, func(h capability.HTTPSKey) bool { return h.Params == "certificateARNs" }) || slices.ContainsFunc(auto.HTTPS, func(h capability.HTTPSKey) bool {
		return h.Params == "sslRedirectPort" || h.Key == "alb.ingress.kubernetes.io/create-acm-cert"
	}) {
		t.Errorf("https %+v", auto.HTTPS)
	}
	if auto.Unread("alb.ingress.kubernetes.io/group.name") {
		t.Errorf("group.name, which Auto Mode ignores, read as unknown")
	}
	auto2 := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	for _, c := range []struct{ ann, want string }{
		{"    alb.ingress.kubernetes.io/acm-pca-arn: arn:aws:acm-pca:us-east-2:111122223333:certificate-authority/abc", "acm-pca-arn"},
		{"    alb.ingress.kubernetes.io/dry-run-plan: \"true\"", "dry-run-plan"},
	} {
		r, err := Translate([]*unstructured.Unstructured{u(t, albClass), u(t, strings.Replace(eksIngress, "%s", c.ann, 1)), svcWith(t, "web", "{}")}, platform.EKS, platform.EKS, m, nil, Source{Profile: auto2})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, c.want) {
			t.Errorf("%s: not asked: %+v", c.want, r.Decisions)
		}
	}
}

// check that a RuntimeClass the Pods name places them, on Windows or off it, and one the export doesn't hold leaves it unsure, second review item 6
func TestDefaultDenyRuntimeClass(t *testing.T) {
	rc := func(name, os string) *unstructured.Unstructured {
		return u(t, `{apiVersion: node.k8s.io/v1, kind: RuntimeClass, metadata: {name: `+name+`}, handler: runhcs-wcow-process, scheduling: {nodeSelector: {kubernetes.io/os: `+os+`}}}`)
	}
	for _, c := range []struct {
		name string
		objs []*unstructured.Unstructured
		want string
	}{
		{"windows class", []*unstructured.Unstructured{rc("wcow", "windows")}, Equivalent},
		{"linux class", []*unstructured.Unstructured{rc("wcow", "linux")}, AcceptUnenforced},
		{"class not in the export", nil, ""},
	} {
		dep := u(t, strings.Replace(denyDeployment, "%s", ", runtimeClassName: wcow", 1))
		r, err := Translate(append(c.objs, dep), platform.AKS, platform.EKS, load(t), nil, Source{Nodes: swiftAll})
		if err != nil {
			t.Fatal(err)
		}
		if d := decisionOf(r, "default-deny/Deployment/shop/web"); d == nil || d.Default != c.want {
			t.Errorf("%s: decision %+v", c.name, d)
		}
	}
	// an os-sku pin SetDrift can't resolve is unsure, so there's no default
	dep := u(t, strings.Replace(denyDeployment, "%s", ", nodeSelector: {kubernetes.azure.com/os-sku: Windows2022}", 1))
	r, err := Translate([]*unstructured.Unstructured{dep}, platform.AKS, platform.EKS, load(t), nil, Source{Nodes: swiftAll})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "default-deny/Deployment/shop/web"); d == nil || d.Default != "" || !strings.Contains(d.What, "aren't pinned") {
		t.Errorf("os-sku: decision %+v", d)
	}
}

// check that another platform's FrontendConfig is left out on its own, read off the Ingresses naming it, second review item 9
func TestFrontendConfigLeftOut(t *testing.T) {
	fc := u(t, `{apiVersion: networking.gke.io/v1beta1, kind: FrontendConfig, metadata: {name: shop, namespace: shop}, spec: {redirectToHttps: {enabled: true}}}`)
	r, err := Translate([]*unstructured.Unstructured{u(t, gkeFrontendIngress), fc}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if p := patchFor(r, "FrontendConfig", "shop"); p == nil || !p.Delete {
		t.Errorf("FrontendConfig not left out: %+v", p)
	}
	if slices.ContainsFunc(r.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, "object/") }) {
		t.Errorf("asked about an object: %+v", r.Decisions)
	}
}

// check that the note on Auto Mode's IngressClass says the variant was assumed when no target profile names one, second review item 13
func TestAutoModeAssumedNote(t *testing.T) {
	ing := u(t, gkeFrontendIngress)
	r, err := Translate([]*unstructured.Unstructured{ing}, platform.GKE, platform.EKS, load(t), []Decision{{Feature: "ingress-exposure/shop/web", Choose: External}}, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.Notes, " "), "was assumed") {
		t.Errorf("no assumed note: %v", r.Notes)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
