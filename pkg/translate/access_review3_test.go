// tests what the third review of the network decisions found: actions forwarding to a Service, backend Services the export doesn't hold, a Service's unknown annotations, and the group's HTTPS and FrontendConfig fields

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/inventory"
	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// an ALB Ingress whose admin rule forwards through the actions.admin annotation
const actionIngress = `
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
      http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: admin, port: {name: use-annotation}}}}]}
    - host: shop.acme.com
      http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}`

// check that a rule forwarding through an action to one Service reads that Service's sign-in, and that an action SetDrift can't read is asked about, third review item 1
func TestActionForwardAuth(t *testing.T) {
	const cognito = `{alb.ingress.kubernetes.io/auth-type: cognito}`
	for _, c := range []struct {
		name, action, admin, want string
	}{
		{"forward to one Service", `    alb.ingress.kubernetes.io/actions.admin: '{"type":"forward","forwardConfig":{"targetGroups":[{"serviceName":"admin","servicePort":"80"}]}}'`, cognito, "Service admin's alb.ingress.kubernetes.io/auth-type"},
		{"forward to a Service missing from the export", `    alb.ingress.kubernetes.io/actions.admin: '{"type":"forward","forwardConfig":{"targetGroups":[{"serviceName":"billing","servicePort":"80"}]}}'`, cognito, "Service billing isn't in the export"},
		{"missing action", "", `{}`, "alb.ingress.kubernetes.io/actions.admin is missing"},
		{"action that doesn't parse", `    alb.ingress.kubernetes.io/actions.admin: 'forward'`, `{}`, "doesn't parse"},
		// forwarding to two target groups the controller reads the Ingress's sign-in alone, so admin's isn't asked
		{"forward to two Services", `    alb.ingress.kubernetes.io/actions.admin: '{"type":"forward","forwardConfig":{"targetGroups":[{"serviceName":"admin","servicePort":"80"},{"serviceName":"web","servicePort":"80"}]}}'`, cognito, ""},
		{"fixed response", `    alb.ingress.kubernetes.io/actions.admin: '{"type":"fixed-response","fixedResponseConfig":{"statusCode":"404"}}'`, cognito, ""},
	} {
		ing := u(t, strings.Replace(actionIngress, "%s", c.action, 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, albClass), ing, svcWith(t, "admin", c.admin), svcWith(t, "web", `{}`)}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if c.want == "" {
			if d != nil {
				t.Errorf("%s: asked: %+v", c.name, d)
			}
			continue
		}
		if d == nil || d.Default != Internal || !strings.Contains(d.What, c.want) {
			t.Errorf("%s: want %q asked: %+v", c.name, c.want, r.Decisions)
		}
	}
}

// check that a backend Service the export doesn't hold is asked about, on the Load Balancer Controller and on GKE, third review item 2
func TestMissingBackendServiceAsked(t *testing.T) {
	ing := u(t, strings.Replace(eksIngress, "%s", "", 1))
	r, err := Translate([]*unstructured.Unstructured{u(t, albClass), ing}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "Service web isn't in the export") {
		t.Errorf("missing Service not asked on EKS: %+v", r.Decisions)
	}
	gke := u(t, `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}
spec:
  rules: [{host: shop.acme.com, http: {paths: [{path: /, pathType: Prefix, backend: {service: {name: web, port: {number: 80}}}}]}}]`)
	r, err = Translate([]*unstructured.Unstructured{gke}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d == nil || !strings.Contains(d.What, "Service web isn't in the export") {
		t.Errorf("missing Service not asked on GKE: %+v", r.Decisions)
	}
	// held, with no backend-config, nothing is asked
	svc := u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop}, spec: {type: NodePort, ports: [{port: 80}]}}`)
	r, err = Translate([]*unstructured.Unstructured{gke, svc}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "ingress-access/shop/web"); d != nil {
		t.Errorf("held Service asked on GKE: %+v", d)
	}
}

// check that an annotation of the controller's family on a backend Service SetDrift doesn't know is asked about, and a known one isn't, third review item 5
func TestServiceUnknownAnnotationAsked(t *testing.T) {
	for _, c := range []struct {
		svc string
		ask bool
	}{
		{`{alb.ingress.kubernetes.io/zz-new-allowlist: 203.0.113.0/24}`, true},
		{`{alb.ingress.kubernetes.io/healthcheck-path: /healthz}`, false},
	} {
		ing := u(t, strings.Replace(eksIngress, "%s", "", 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, albClass), ing, svcWith(t, "web", c.svc)}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if (d != nil) != c.ask || (d != nil && !strings.Contains(d.What, "Service web's alb.ingress.kubernetes.io/zz-new-allowlist")) {
			t.Errorf("%s: asked %v, want %v: %+v", c.svc, d != nil, c.ask, d)
		}
	}
}

// check that losing group.name on Auto Mode asks only when another member sets something for the whole group, and is a note otherwise, third review item 4
func TestAutoModeGroupLoss(t *testing.T) {
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	for _, c := range []struct {
		name, other string
		ask         bool
	}{
		{"alone in its group", "", false},
		{"a member's WAF", "    alb.ingress.kubernetes.io/wafv2-acl-arn: arn:aws:wafv2:us-east-2:111122223333:regional/webacl/shop/abc", true},
		{"a member's ranges", "    alb.ingress.kubernetes.io/inbound-cidrs: 203.0.113.0/24", true},
		{"a member's redirect", "    alb.ingress.kubernetes.io/ssl-redirect: \"443\"", true},
		// listen-ports is each member's own, not the group's, so it doesn't cover web
		{"a member's own listeners", "    alb.ingress.kubernetes.io/listen-ports: '[{\"HTTPS\":443}]'", false},
	} {
		objs := []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		if c.other != "" {
			objs = append(objs, groupIngress(t, "admin", c.other))
		}
		r, err := Translate(objs, platform.EKS, platform.EKS, load(t), nil, Source{Profile: auto})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if (d != nil) != c.ask || (d != nil && !strings.Contains(d.What, "group.name")) {
			t.Errorf("%s: asked %v, want %v: %+v", c.name, d != nil, c.ask, d)
		}
		noted := slices.ContainsFunc(r.Notes, func(n string) bool { return strings.HasPrefix(n, "shop/web leaves IngressGroup shop") })
		if noted == c.ask {
			t.Errorf("%s: noted %v: %v", c.name, noted, r.Notes)
		}
	}
}

// check that every mark a default-deny label needs is one the node summary counts, and that the snapshot's node counts reach the translation only when it read the marks
func TestDefaultDenyMarksRead(t *testing.T) {
	for _, pl := range load(t).Platforms {
		for _, dd := range pl.Translate.DefaultDeny {
			if dd.Mark != "" && !slices.Contains(inventory.MarkLabels, dd.Mark) {
				t.Errorf("%s: mark %s isn't in inventory.MarkLabels, so no snapshot counts it", pl.Name, dd.Mark)
			}
			if dd.Mark != "" && dd.Nodes["kubernetes.io/os"] == "" {
				t.Errorf("%s: mark %s needs nodes' kubernetes.io/os, which the counts key on", pl.Name, dd.Mark)
			}
		}
	}
	snap := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Nodes: &snapshotv1alpha1.NodeSummary{Count: 2, Platforms: map[string]int32{"windows/amd64": 2}, Marked: map[string]int32{swiftMark: 2}, MarkedRead: true}}}
	sh := ShapeOf(snap)
	if !sh.MarkedRead || sh.Marked[swiftMark] != 2 || sh.Platforms["windows/amd64"] != 2 {
		t.Errorf("shape %+v", sh)
	}
	src, err := exportSource(t.TempDir(), nil, sh, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if src.Nodes == nil || src.Nodes.Marked[swiftMark] != 2 {
		t.Errorf("source nodes %+v", src.Nodes)
	}
	// a snapshot from before the marks were read leaves the nodes unread
	snap.Inventory.Nodes.MarkedRead = false
	if src, _ := exportSource(t.TempDir(), nil, ShapeOf(snap), Options{}); src.Nodes != nil {
		t.Errorf("unread marks read: %+v", src.Nodes)
	}
}

// check that another member's own listeners don't make an Ingress HTTPS only, only what the controller applies to the whole group does, third review item 6, mutant M6
func TestGroupHTTPSOnlyGroupKeys(t *testing.T) {
	const allowHTTP = "/metadata/annotations/kubernetes.io~1ingress.allow-http"
	for _, c := range []struct {
		name, other string
		https       bool
	}{
		{"a member's listen-ports", "    alb.ingress.kubernetes.io/listen-ports: '[{\"HTTPS\":443}]'", false},
		{"a member's ssl-redirect", "    alb.ingress.kubernetes.io/ssl-redirect: \"443\"", true},
	} {
		objs := []*unstructured.Unstructured{u(t, albClass), groupIngress(t, "web", ""), groupIngress(t, "admin", c.other), svcWith(t, "web", "{}"), svcWith(t, "admin", "{}")}
		r, err := Translate(objs, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		op := opAt(patchFor(r, "Ingress", "web"), allowHTTP)
		if got := op != nil && op.Value == "false"; got != c.https {
			t.Errorf("%s: web HTTPS only %v, want %v", c.name, got, c.https)
		}
		if d := decisionOf(r, "https-only/Ingress/shop/web"); d != nil {
			t.Errorf("%s: asked: %+v", c.name, d)
		}
	}
}

// check that a FrontendConfig that redirects and sets a field SetDrift doesn't model is asked about, HTTPS only by default, third review item 6, mutant M17
func TestFrontendConfigRedirectUnknownField(t *testing.T) {
	fc := u(t, `{apiVersion: networking.gke.io/v1beta1, kind: FrontendConfig, metadata: {name: shop, namespace: shop}, spec: {redirectToHttps: {enabled: true}, zzNewField: on}}`)
	r, err := Translate([]*unstructured.Unstructured{u(t, gkeFrontendIngress), fc}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "https-only/Ingress/shop/web"); d == nil || d.Default != Equivalent || !strings.Contains(d.What, "zzNewField") {
		t.Errorf("not asked: %+v", r.Decisions)
	}
}

// check that a renamed params field below another, subnets.tags and listeners' listenerAttributes, is asked about moving to Auto Mode, which reads them only as subnets.matchTags and attributes, third review item 3
func TestAutoModeNestedRenames(t *testing.T) {
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	for _, c := range []struct{ name, spec, want string }{
		{"subnets.tags", `{scheme: internet-facing, subnets: {tags: {team: [shop]}}}`, "params.subnets.tags"},
		{"listeners' listenerAttributes", `{scheme: internet-facing, listeners: [{port: 443, protocol: HTTPS, listenerAttributes: [{key: routing.http.response.server.enabled, value: "false"}]}]}`, "params.listeners.listenerAttributes"},
		{"subnets by id", `{scheme: internet-facing, subnets: {ids: [subnet-0123]}}`, ""},
	} {
		ing := u(t, strings.Replace(eksIngress, "%s", "", 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, c.spec), ing, svcWith(t, "web", "{}")}, platform.EKS, platform.EKS, load(t), nil, Source{Profile: auto})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if c.want == "" {
			if d != nil {
				t.Errorf("%s: asked: %+v", c.name, d)
			}
			continue
		}
		if d == nil || !strings.Contains(d.What, c.want) {
			t.Errorf("%s: not asked: %+v", c.name, r.Decisions)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
