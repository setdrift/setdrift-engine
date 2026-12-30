// tests what the review of the network decisions found missed: listeners from IngressClassParams, a FrontendConfig's redirect, every params field, where AKS enforces default-deny, AKS's union of ranges, invalid ranges and what Auto Mode doesn't read

package translate

import (
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// an ALB class loading IngressClassParams shop, whose spec is the %s
const lbcParamsClass = `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb, parameters: {apiGroup: elbv2.k8s.aws, kind: IngressClassParams, name: shop}}}`

// shopParams gives back IngressClassParams shop with the spec, a YAML flow map
func shopParams(t *testing.T, spec string) *unstructured.Unstructured {
	return u(t, `{apiVersion: elbv2.k8s.aws/v1beta1, kind: IngressClassParams, metadata: {name: shop}, spec: `+spec+`}`)
}

// check that HTTPS only is read from the params' certificateArn and sslRedirectPort and from create-acm-cert, the way the Load Balancer Controller works out its listeners, review item 1
func TestHTTPSFromParams(t *testing.T) {
	const allowHTTP = "/metadata/annotations/kubernetes.io~1ingress.allow-http"
	for _, c := range []struct {
		name, spec, ann string
		https           bool
	}{
		{"params certificate", `{certificateArn: [arn:aws:acm:us-east-2:111122223333:certificate/abc]}`, "", true},
		{"params certificate with HTTP named", `{certificateArn: [arn:aws:acm:us-east-2:111122223333:certificate/abc]}`, `    alb.ingress.kubernetes.io/listen-ports: '[{"HTTP":80},{"HTTPS":443}]'`, false},
		{"params redirect", `{sslRedirectPort: "443"}`, `    alb.ingress.kubernetes.io/listen-ports: '[{"HTTP":80},{"HTTPS":443}]'`, true},
		{"create-acm-cert", `{}`, `    alb.ingress.kubernetes.io/create-acm-cert: "true"`, true},
		{"nothing", `{}`, "", false},
	} {
		ing := u(t, strings.Replace(eksIngress, "%s", c.ann, 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, c.spec), ing, svcWith(t, "web", "{}")}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		op := opAt(patchFor(r, "Ingress", "web"), allowHTTP)
		if got := op != nil && op.Value == "false"; got != c.https {
			t.Errorf("%s: HTTPS only %v, want %v: %+v", c.name, got, c.https, patchFor(r, "Ingress", "web"))
		}
	}
	// Auto Mode's params name it certificateARNs
	cls := u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: eks.amazonaws.com/alb, parameters: {apiGroup: eks.amazonaws.com, kind: IngressClassParams, name: shop}}}`)
	params := u(t, `{apiVersion: eks.amazonaws.com/v1, kind: IngressClassParams, metadata: {name: shop}, spec: {scheme: internet-facing, certificateARNs: [arn:aws:acm:us-east-2:111122223333:certificate/abc]}}`)
	r, err := Translate([]*unstructured.Unstructured{cls, params, u(t, strings.Replace(eksIngress, "%s", "", 1))}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if op := opAt(patchFor(r, "Ingress", "web"), allowHTTP); op == nil || op.Value != "false" {
		t.Errorf("Auto Mode certificateARNs: not HTTPS only: %+v", patchFor(r, "Ingress", "web"))
	}
}

// a GKE Ingress naming FrontendConfig shop
const gkeFrontendIngress = `
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce, networking.gke.io/v1beta1.FrontendConfig: shop}}
spec:
  rules: [{host: shop.acme.com}]`

// check that a FrontendConfig's redirect carries over, its TLS policy is noted, and one the export doesn't hold is asked about, HTTPS only by default, review item 2
func TestFrontendConfigRedirect(t *testing.T) {
	const redirect = "/metadata/annotations/alb.ingress.kubernetes.io~1ssl-redirect"
	ing := u(t, gkeFrontendIngress)
	fc := u(t, `{apiVersion: networking.gke.io/v1beta1, kind: FrontendConfig, metadata: {name: shop, namespace: shop}, spec: {sslPolicy: modern, redirectToHttps: {enabled: true}}}`)
	r, err := Translate([]*unstructured.Unstructured{ing, fc}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if op := opAt(patchFor(r, "Ingress", "web"), redirect); op == nil || op.Value != "443" {
		t.Errorf("redirect not written: %+v", patchFor(r, "Ingress", "web"))
	}
	if !strings.Contains(strings.Join(r.Notes, " "), "sslPolicy") {
		t.Errorf("TLS policy not noted: %v", r.Notes)
	}
	// redirect off writes nothing
	off := fc.DeepCopy()
	_ = unstructured.SetNestedField(off.Object, false, "spec", "redirectToHttps", "enabled")
	r, err = Translate([]*unstructured.Unstructured{ing, off}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if opAt(patchFor(r, "Ingress", "web"), redirect) != nil {
		t.Errorf("redirect off still written")
	}
	// missing, it may redirect, so it's asked, HTTPS only by default
	r, err = Translate([]*unstructured.Unstructured{ing}, platform.GKE, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if d := decisionOf(r, "https-only/Ingress/shop/web"); d == nil || d.Default != Equivalent || !strings.Contains(d.What, "doesn't hold") {
		t.Fatalf("missing FrontendConfig not asked: %+v", r.Decisions)
	}
	if op := opAt(patchFor(r, "Ingress", "web"), "/metadata/annotations/alb.ingress.kubernetes.io~1listen-ports"); op == nil || op.Value != `[{"HTTPS":443}]` {
		t.Errorf("not HTTPS only by default: %+v", patchFor(r, "Ingress", "web"))
	}
}

// check that every IngressClassParams field is carried, asked about or listed, none deleted unread, and that WAF none restricts nothing, review item 3
func TestParamsFieldsRead(t *testing.T) {
	for _, c := range []struct{ name, spec, ann, ask string }{
		{"wafv2AclArn", `{wafv2AclArn: arn:aws:wafv2:us-east-2:111122223333:regional/webacl/shop/abc}`, "", "params.wafv2AclArn"},
		{"wafv2AclName", `{wafv2AclName: shop}`, "", "params.wafv2AclName"},
		{"legacy prefix lists", `{PrefixListsIDs: [pl-0123]}`, "", "params.PrefixListsIDs"},
		{"unknown field", `{zzNewField: on}`, "", "params.zzNewField"},
		{"waf none", `{wafv2AclArn: none}`, "    alb.ingress.kubernetes.io/wafv2-acl-name: none", ""},
		{"tags", `{tags: [{key: team, value: shop}]}`, "", ""},
	} {
		ing := u(t, strings.Replace(eksIngress, "%s", c.ann, 1))
		r, err := Translate([]*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, c.spec), ing, svcWith(t, "web", "{}")}, platform.EKS, platform.GKE, load(t), nil, Source{})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if c.ask == "" {
			if d != nil {
				t.Errorf("%s: asked: %+v", c.name, d)
			}
			continue
		}
		if d == nil || d.Default != Internal || !strings.Contains(d.What, c.ask) {
			t.Errorf("%s: decision %+v", c.name, r.Decisions)
		}
	}
	// a field that only configures the load balancer is listed as dropped
	r, err := Translate([]*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, `{tags: [{key: team, value: shop}]}`), u(t, strings.Replace(eksIngress, "%s", "", 1))}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(r.Notes, " "), "params.tags") {
		t.Errorf("tags not listed as dropped: %v", r.Notes)
	}
}

// a Deployment with AKS's default-deny label, its template's spec the %s
const denyDeployment = `
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: shop}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web, kubernetes.azure.com/enable-default-deny: "true"}}
    spec: {containers: [{name: web, image: nginx}]%s}`

// the source's node counts, every Windows node in a SwiftV2 pool, one of three, none, for the default-deny tests
var (
	swiftMark = "kubernetes.azure.com/podnetwork-multi-tenancy-enabled windows"
	swiftAll  = &Nodes{Platforms: map[string]int{"windows/amd64": 2, "linux/amd64": 3}, Marked: map[string]int{swiftMark: 2}}
	swiftSome = &Nodes{Platforms: map[string]int{"windows/amd64": 3, "linux/amd64": 3}, Marked: map[string]int{swiftMark: 1}}
	swiftNone = &Nodes{Platforms: map[string]int{"windows/amd64": 2, "linux/amd64": 3}, Marked: map[string]int{}}
	winPinned = ", nodeSelector: {kubernetes.io/os: windows}"
	markSpec  = ", nodeSelector: {kubernetes.io/os: windows, kubernetes.azure.com/podnetwork-multi-tenancy-enabled: \"true\"}"
)

// check that default-deny never defaults to what breaks a Pod that worked on the source (owner, 12-29), equivalent only for Pods pinned to Windows SwiftV2 nodes, accept-unenforced for Pods off them or a source with none, and no default when it can't be told
func TestDefaultDenyWindowsOnly(t *testing.T) {
	for _, c := range []struct {
		name, spec string
		nodes      *Nodes
		want       string
	}{
		{"unpinned, nodes unread", "", nil, ""},
		{"unpinned, SwiftV2 pools", "", swiftAll, ""},
		{"unpinned, no SwiftV2 pools", "", swiftNone, AcceptUnenforced},
		{"pinned to linux, nodes unread", ", nodeSelector: {kubernetes.io/os: linux}", nil, AcceptUnenforced},
		{"windows, every Windows node SwiftV2", winPinned, swiftAll, Equivalent},
		{"windows, some Windows nodes SwiftV2", winPinned, swiftSome, ""},
		{"windows and the SwiftV2 mark", markSpec, swiftSome, Equivalent},
		{"windows and the mark by affinity", ", affinity: {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [{key: kubernetes.io/os, operator: In, values: [windows]}, {key: kubernetes.azure.com/podnetwork-multi-tenancy-enabled, operator: Exists}]}]}}}", swiftSome, Equivalent},
		{"windows, nodes unread", winPinned, nil, ""},
		{"windows, no SwiftV2 pools", winPinned, swiftNone, AcceptUnenforced},
		{"affinity", ", affinity: {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [{key: kubernetes.io/os, operator: In, values: [windows]}]}]}}}", swiftAll, Equivalent},
		{"affinity off windows", ", affinity: {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [{key: kubernetes.io/os, operator: NotIn, values: [windows]}]}]}}}", swiftAll, AcceptUnenforced},
		{"affinity with a linux term", ", affinity: {nodeAffinity: {requiredDuringSchedulingIgnoredDuringExecution: {nodeSelectorTerms: [{matchExpressions: [{key: kubernetes.io/os, operator: In, values: [windows]}]}, {matchExpressions: [{key: kubernetes.io/os, operator: In, values: [linux]}]}]}}}", swiftAll, ""},
	} {
		dep := u(t, strings.Replace(denyDeployment, "%s", c.spec, 1))
		r, err := Translate([]*unstructured.Unstructured{dep}, platform.AKS, platform.EKS, load(t), nil, Source{Nodes: c.nodes})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "default-deny/Deployment/shop/web")
		if d == nil || d.Default != c.want || !strings.Contains(d.What, "SwiftV2") {
			t.Errorf("%s: decision %+v", c.name, d)
		}
		if d != nil && c.want == "" && !strings.Contains(d.What, "There's no default") {
			t.Errorf("%s: both outcomes not laid out: %s", c.name, d.What)
		}
		if got := slices.ContainsFunc(r.Added, func(a *unstructured.Unstructured) bool { return a.GetKind() == "NetworkPolicy" }); got != (c.want == Equivalent) {
			t.Errorf("%s: policy written %v", c.name, got)
		}
		noted := slices.ContainsFunc(r.Notes, func(n string) bool { return strings.Contains(n, "did nothing on the source") })
		if noted != (c.nodes == swiftNone && c.want == AcceptUnenforced && !strings.Contains(c.spec, "linux") && !strings.Contains(c.spec, "NotIn")) {
			t.Errorf("%s: noted %v: %v", c.name, noted, r.Notes)
		}
	}
}

// check that the policy selects on the deny label with the Pod's own labels, so a Pod without it isn't caught, and that its name carries the kind, review item 5
func TestDefaultDenySelector(t *testing.T) {
	dep := u(t, strings.Replace(denyDeployment, "%s", "", 1))
	sts := dep.DeepCopy()
	sts.SetKind("StatefulSet")
	eq := []Decision{{Feature: "default-deny/Deployment/shop/web", Choose: Equivalent}, {Feature: "default-deny/StatefulSet/shop/web", Choose: Equivalent}}
	r, err := Translate([]*unstructured.Unstructured{dep, sts}, platform.AKS, platform.EKS, load(t), eq, Source{})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, a := range r.Added {
		if a.GetKind() != "NetworkPolicy" {
			continue
		}
		names = append(names, a.GetName())
		sel, _, _ := unstructured.NestedStringMap(a.Object, "spec", "podSelector", "matchLabels")
		if sel["kubernetes.azure.com/enable-default-deny"] != "true" || sel["app"] != "web" {
			t.Errorf("selector %v", sel)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"web-deployment-default-deny", "web-statefulset-default-deny"}) {
		t.Errorf("names %v", names)
	}
	// the label stays on the Pods, the policy selects on it
	if p := patchFor(r, "Deployment", "web"); p != nil && opAt(p, "/spec/template/metadata/labels/kubernetes.azure.com~1enable-default-deny") != nil {
		t.Errorf("deny label removed: %+v", p.Ops)
	}
}

// check that an AKS source's ranges are the field's, the annotation's and azure-allowed-ip-ranges' together, while EKS's field wins over the annotation, review item 6
func TestAKSRangesUnion(t *testing.T) {
	svc := func(ann, ranges string) *unstructured.Unstructured {
		return u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop, annotations: {`+ann+`}}, spec: {type: LoadBalancer, loadBalancerSourceRanges: [`+ranges+`], ports: [{port: 443}]}}`)
	}
	r, err := Translate([]*unstructured.Unstructured{svc(`service.beta.kubernetes.io/load-balancer-source-ranges: 198.51.100.0/24, service.beta.kubernetes.io/azure-allowed-ip-ranges: 192.0.2.0/24`, "203.0.113.0/24")}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	op := opAt(patchFor(r, "Service", "web"), "/spec/loadBalancerSourceRanges")
	if got, _ := op.Value.([]any); op == nil || len(got) != 3 {
		t.Errorf("AKS ranges not unioned: %+v", patchFor(r, "Service", "web"))
	}
	r, err = Translate([]*unstructured.Unstructured{svc(`service.beta.kubernetes.io/load-balancer-source-ranges: 198.51.100.0/24, service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing`, "203.0.113.0/24")}, platform.EKS, platform.GKE, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	if op := opAt(patchFor(r, "Service", "web"), "/spec/loadBalancerSourceRanges"); op != nil {
		t.Errorf("EKS field didn't win: %+v", op)
	}
}

// check that ranges that aren't CIDRs aren't copied and are asked about, internal by default, review item 7
func TestInvalidRangesAsked(t *testing.T) {
	svc := u(t, `{apiVersion: v1, kind: Service, metadata: {name: web, namespace: shop, annotations: {service.beta.kubernetes.io/azure-allowed-ip-ranges: "203.0.113.0/24,office"}}, spec: {type: LoadBalancer, ports: [{port: 443}]}}`)
	r, err := Translate([]*unstructured.Unstructured{svc}, platform.AKS, platform.EKS, load(t), nil, Source{})
	if err != nil {
		t.Fatal(err)
	}
	op := opAt(patchFor(r, "Service", "web"), "/spec/loadBalancerSourceRanges")
	if got, _ := op.Value.([]any); op == nil || !slices.Equal(got, []any{"203.0.113.0/24"}) {
		t.Errorf("ranges %+v", patchFor(r, "Service", "web"))
	}
	if d := decisionOf(r, "service-access/shop/web"); d == nil || d.Default != Internal || !strings.Contains(d.What, "office") {
		t.Errorf("invalid range not asked: %+v", r.Decisions)
	}
}

// check that an Ingress of the Load Balancer Controller's moving within EKS to Auto Mode asks when it sets what Auto Mode's controller doesn't read, leave-out by default, review item 8
func TestAutoModeUnsupported(t *testing.T) {
	auto := profile(t, "target:\n  platform: eks\n  variant: auto-mode\n")
	cls := u(t, `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`)
	for _, c := range []struct {
		name string
		objs []*unstructured.Unstructured
		ask  string
	}{
		{"waf classic", []*unstructured.Unstructured{cls, u(t, strings.Replace(eksIngress, "%s", "    alb.ingress.kubernetes.io/waf-acl-id: abc", 1))}, "waf-acl-id"},
		{"params redirect", []*unstructured.Unstructured{u(t, lbcParamsClass), shopParams(t, `{sslRedirectPort: "443"}`), u(t, strings.Replace(eksIngress, "%s", "", 1))}, "params.sslRedirectPort"},
		{"nothing lost", []*unstructured.Unstructured{cls, u(t, strings.Replace(eksIngress, "%s", "", 1))}, ""},
	} {
		r, err := Translate(c.objs, platform.EKS, platform.EKS, load(t), nil, Source{Profile: auto})
		if err != nil {
			t.Fatal(err)
		}
		d := decisionOf(r, "ingress-access/shop/web")
		if c.ask == "" {
			if d != nil {
				t.Errorf("%s: asked %+v", c.name, d)
			}
			continue
		}
		if d == nil || d.Default != LeaveOut || !strings.Contains(d.What, c.ask) {
			t.Errorf("%s: decision %+v", c.name, r.Decisions)
		}
		if p := patchFor(r, "Ingress", "web"); p == nil || !p.Delete {
			t.Errorf("%s: not left out by default", c.name)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
