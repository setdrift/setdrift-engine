// tests that an Ingress's exposure is read by the controller that serves it on the source, by that controller's own rules, and that every Ingress whose class goes is moved
// the expected exposures come from the controllers' sources and Microsoft Learn, linked at each test, never from SetDrift's platform tables
// each test has a ground-truth e2e case under test/e2e/groundtruth/cases/ingress/

package translate

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// written gives back the exposure a translation wrote for an Ingress on EKS or GKE, internal, external, or empty when it wrote none
func written(t *testing.T, r *Result, name string) string {
	t.Helper()
	p := patchFor(r, "Ingress", name)
	if p == nil {
		return ""
	}
	// the last op at a path is what's written, a class annotation is removed before the target's is added
	opAt := func(p *Patch, path string) *Op {
		for i := len(p.Ops) - 1; i >= 0; i-- {
			if p.Ops[i].Path == path {
				return &p.Ops[i]
			}
		}
		return nil
	}
	// EKS's scheme annotation, https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/#scheme
	if op := opAt(p, "/metadata/annotations/alb.ingress.kubernetes.io~1scheme"); op != nil && op.Op == "add" {
		switch op.Value {
		case "internal":
			return "internal"
		case "internet-facing":
			return "external"
		}
	}
	// GKE's class annotation, https://cloud.google.com/kubernetes-engine/docs/concepts/ingress#controller_summary
	if op := opAt(p, "/metadata/annotations/kubernetes.io~1ingress.class"); op != nil && op.Op == "add" {
		switch op.Value {
		case "gce-internal":
			return "internal"
		case "gce":
			return "external"
		}
	}
	return ""
}

// asked gives back the undecided decisions whose feature starts with prefix
func asked(r *Result, prefix string) []Decision {
	var out []Decision
	for _, d := range r.Undecided() {
		if strings.HasPrefix(d.Feature, prefix) {
			out = append(out, d)
		}
	}
	return out
}

// translateIngress translates the documents from one platform to another
func translateIngress(t *testing.T, from, to platform.Distribution, earlier []Decision, docs ...string) *Result {
	t.Helper()
	return translateIngressFrom(t, from, to, earlier, Source{}, docs...)
}

// gkeIngressOn is a source whose cloud inventory lists GKE's HttpLoadBalancing add-on as on, as export --cloud reads it
var gkeIngressOn = Source{Addons: []string{"httpLoadBalancing"}, AddonsRead: true}

// translateIngressFrom is translateIngress with what the export knows about its source
func translateIngressFrom(t *testing.T, from, to platform.Distribution, earlier []Decision, src Source, docs ...string) *Result {
	t.Helper()
	var objs []*unstructured.Unstructured
	for _, d := range docs {
		objs = append(objs, u(t, d))
	}
	r, err := Translate(objs, from, to, load(t), earlier, src)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// application routing's default IngressClass and the custom one Microsoft Learn's private controller example makes
const (
	appRoutingClass = `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: webapprouting.kubernetes.azure.com}, spec: {controller: webapprouting.kubernetes.azure.com/nginx}}`
	appRoutingWeb   = `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {ingressClassName: webapprouting.kubernetes.azure.com, rules: [{host: shop.acme.com}]}}`
)

// check that App Routing's default class reads internal when its default NginxIngressController is internal, and is asked about when the export doesn't hold that controller
// the default controller's Service takes its loadBalancerAnnotations, which the add-on sets from defaultIngressControllerType
// https://learn.microsoft.com/azure/aks/app-routing-nginx-configuration#control-the-default-nginx-ingress-controller-configuration read 2026-12-29
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/default.go#L93-L102
func TestAppRoutingDefaultController(t *testing.T) {
	internal := `{apiVersion: approuting.kubernetes.azure.com/v1alpha1, kind: NginxIngressController, metadata: {name: default}, spec: {ingressClassName: webapprouting.kubernetes.azure.com, controllerNamePrefix: nginx, loadBalancerAnnotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}}}`
	r := translateIngress(t, platform.AKS, platform.EKS, nil, appRoutingClass, internal, appRoutingWeb)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("an internal default controller: wrote %q, want internal", got)
	}
	// without the NginxIngressController the export can't say, so its never written public
	r = translateIngress(t, platform.AKS, platform.EKS, nil, appRoutingClass, appRoutingWeb)
	if got := written(t, r, "web"); got != "" {
		t.Errorf("no NginxIngressController in the export: wrote %q, want nothing until decided", got)
	}
	if len(asked(r, "ingress-class/webapprouting.kubernetes.azure.com")) != 1 {
		t.Errorf("no NginxIngressController in the export: decisions %+v", r.Decisions)
	}
	// answered in translate-decisions.yaml, the choice is what's written
	r = translateIngress(t, platform.AKS, platform.EKS, []Decision{{Feature: "ingress-class/webapprouting.kubernetes.azure.com", Choose: External}}, appRoutingClass, appRoutingWeb)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("decided external: wrote %q", got)
	}
}

// check that an Ingress of a custom NginxIngressController's class, nginx-internal from Microsoft Learn's example, is moved and stays internal, and its IngressClass goes
// each other NginxIngressController's IngressClass has controller approuting.kubernetes.azure.com/<its name>
// https://learn.microsoft.com/azure/aks/create-nginx-ingress-private-controller read 2026-12-29
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/nginx_ingress_controller.go#L531
// Azure's cloud provider makes a Service internal only for azure-load-balancer-internal exactly "true" and public for "false", so any other value, like "True", is a decision
// "True" gets a public frontend whose security group lets no Internet client in, and "ture" a reachable one
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/azure_loadbalancer.go#L4327-L4333
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/accesscontrol.go#L180-L202
func TestAppRoutingCustomController(t *testing.T) {
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: nginx-internal}, spec: {controller: approuting.kubernetes.azure.com/nginx-internal}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {ingressClassName: nginx-internal, rules: [{host: shop.acme.com}]}}`
	for _, c := range []struct{ value, want string }{{"true", "internal"}, {"True", ""}, {"TRUE", ""}, {" true", ""}, {"ture", ""}, {"", ""}, {"false", "external"}} {
		nic := `{apiVersion: approuting.kubernetes.azure.com/v1alpha1, kind: NginxIngressController, metadata: {name: nginx-internal}, spec: {ingressClassName: nginx-internal, controllerNamePrefix: nginx-internal, loadBalancerAnnotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "` + c.value + `"}}}`
		r := translateIngress(t, platform.AKS, platform.EKS, nil, cls, nic, ing)
		if got := written(t, r, "web"); got != c.want {
			t.Errorf("azure-load-balancer-internal %q: wrote %q, want %s", c.value, got, c.want)
		}
		if p := patchFor(r, "IngressClass", "nginx-internal"); p == nil || !p.Delete {
			t.Errorf("IngressClass nginx-internal isn't left out: %+v", p)
		}
	}
}

// check that AGIC's use-private-ip reads as strconv.ParseBool does, and that without a true value the controller-wide USE_PRIVATE_IP is asked about, once per class
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/annotations/ingress_annotations.go#L327-L339
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/appgw/ingress_rules.go#L74-L76
// https://pkg.go.dev/strconv#ParseBool, 1, t, T, TRUE, true and True are true
func TestAGICPrivateIP(t *testing.T) {
	ing := func(name, v string) string {
		a := ""
		if v != "-" {
			a = `, appgw.ingress.kubernetes.io/use-private-ip: "` + v + `"`
		}
		return `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: ` + name + `, namespace: shop, annotations: {kubernetes.io/ingress.class: azure/application-gateway` + a + `}}, spec: {rules: [{host: shop.acme.com}]}}`
	}
	for _, v := range []string{"true", "True", "TRUE", "1", "t", "T"} {
		r := translateIngress(t, platform.AKS, platform.EKS, nil, ing("web", v))
		if got := written(t, r, "web"); got != "internal" {
			t.Errorf("use-private-ip %q: wrote %q, want internal", v, got)
		}
	}
	// false, a value ParseBool refuses and no annotation all leave it to USE_PRIVATE_IP
	r := translateIngress(t, platform.AKS, platform.EKS, nil, ing("a", "false"), ing("b", "yes"), ing("c", "-"))
	for _, n := range []string{"a", "b", "c"} {
		if got := written(t, r, n); got != "" {
			t.Errorf("%s: wrote %q, want nothing until decided", n, got)
		}
	}
	if d := asked(r, "ingress-class/"); len(d) != 1 || d[0].Feature != "ingress-class/azure/application-gateway" {
		t.Errorf("want one decision for the class, got %+v", d)
	}
	// answered, each takes the choice, and one ParseBool reads true stays internal whatever is chosen
	r = translateIngress(t, platform.AKS, platform.EKS, []Decision{{Feature: "ingress-class/azure/application-gateway", Choose: External}}, ing("a", "false"), ing("c", "-"), ing("d", "1"))
	for n, want := range map[string]string{"a": "external", "c": "external", "d": "internal"} {
		if got := written(t, r, n); got != want {
			t.Errorf("%s decided external: wrote %q, want %s", n, got, want)
		}
	}
}

// the AWS Load Balancer Controller's IngressClass with IngressClassParams, under a custom name
const (
	lbcClass  = `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb-internal}, spec: {controller: ingress.k8s.aws/alb, parameters: {apiGroup: elbv2.k8s.aws, kind: IngressClassParams, name: internal}}}`
	lbcParams = `{apiVersion: elbv2.k8s.aws/v1beta1, kind: IngressClassParams, metadata: {name: internal}, spec: {scheme: internal}}`
)

// check that IngressClassParams.spec.scheme wins over an Ingress's scheme annotation, and that params the export doesn't hold are asked about before anything is public
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L95-L114
func TestLBCParamsScheme(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: alb-internal, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, lbcClass, lbcParams, ing)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("params scheme internal, annotation internet-facing: wrote %q, want internal", got)
	}
	// the same with the chart's class name alb
	alb := strings.Replace(lbcClass, "name: alb-internal", "name: alb", 1)
	r = translateIngress(t, platform.EKS, platform.GKE, nil, alb, lbcParams, strings.Replace(ing, "ingressClassName: alb-internal", "ingressClassName: alb", 1))
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("class alb, params scheme internal: wrote %q, want internal", got)
	}
	// the params aren't in the export, so internet-facing can't be read for certain
	r = translateIngress(t, platform.EKS, platform.GKE, nil, lbcClass, ing)
	if got := written(t, r, "web"); got != "" {
		t.Errorf("params not in the export: wrote %q, want nothing until decided", got)
	}
	if len(asked(r, "ingress-group/shop/web")) != 1 {
		t.Errorf("params not in the export: decisions %+v", r.Decisions)
	}
}

// check that the scheme is decided across an IngressGroup, so a member naming none is public when another member is internet-facing, and conflicting members are asked about
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L268-L291
func TestLBCIngressGroup(t *testing.T) {
	member := func(name, scheme string) string {
		a := ""
		if scheme != "" {
			a = `, alb.ingress.kubernetes.io/scheme: ` + scheme
		}
		return `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: ` + name + `, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop` + a + `}}, spec: {ingressClassName: alb, rules: [{host: ` + name + `.acme.com}]}}`
	}
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, member("web", "internet-facing"), member("api", ""))
	for _, n := range []string{"web", "api"} {
		if got := written(t, r, n); got != "external" {
			t.Errorf("%s in a group with an internet-facing member: wrote %q, want external", n, got)
		}
	}
	r = translateIngress(t, platform.EKS, platform.GKE, nil, cls, member("web", "internet-facing"), member("api", "internal"))
	for _, n := range []string{"web", "api"} {
		if got := written(t, r, n); got != "" {
			t.Errorf("%s in a group with conflicting schemes: wrote %q, want nothing until decided", n, got)
		}
	}
	if d := asked(r, "ingress-group/shop"); len(d) != 1 || !strings.Contains(d[0].What, "builds no load balancer") {
		t.Errorf("conflicting schemes: decisions %+v", r.Decisions)
	}
	// answered, every member of the group takes the choice
	r = translateIngress(t, platform.EKS, platform.GKE, []Decision{{Feature: "ingress-group/shop", Choose: Internal}}, cls, member("web", "internet-facing"), member("api", "internal"))
	for _, n := range []string{"web", "api"} {
		if got := written(t, r, n); got != "internal" {
			t.Errorf("%s decided internal: wrote %q", n, got)
		}
	}
}

// check that an Ingress on a custom-named class of the AWS Load Balancer Controller is moved with its class, not left on a class that's taken out
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L95-L114 resolves the class through its IngressClass, whatever its name
func TestCustomClassMoved(t *testing.T) {
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb-internal}, spec: {controller: ingress.k8s.aws/alb}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}, spec: {ingressClassName: alb-internal, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, ing)
	if p := patchFor(r, "IngressClass", "alb-internal"); p == nil || !p.Delete {
		t.Fatalf("IngressClass alb-internal isn't left out: %+v", p)
	}
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("wrote %q, want internal", got)
	}
	if p := patchFor(r, "Ingress", "web"); p == nil || opAt(p, "/spec/ingressClassName") == nil || opAt(p, "/spec/ingressClassName").Op != "remove" {
		t.Errorf("its ingressClassName isn't removed: %+v", p)
	}
	// a class of a controller no platform owns, like a self-managed nginx, stays with its Ingress, whatever its name
	own := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: k8s.io/ingress-nginx}}`
	r = translateIngress(t, platform.EKS, platform.GKE, nil, own, strings.Replace(ing, "alb-internal", "alb", 1))
	// only another cloud's annotations, which nginx never reads, may go
	if p := patchFor(r, "Ingress", "web"); p != nil && (opAt(p, "/spec/ingressClassName") != nil || opAt(p, "/metadata/annotations/kubernetes.io~1ingress.class") != nil) {
		t.Errorf("an Ingress of a self-managed nginx class named alb is moved: %+v", p)
	}
}

// check that an Ingress naming no class is moved from GKE, where ingress-gce serves it as an external load balancer, and left alone from EKS, where no controller serves it without a default class
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L331-L354
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L261-L265, manageIngressesWithoutIngressClass is off by default
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L76-L86 takes the default IngressClass
func TestClasslessIngress(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {rules: [{host: shop.acme.com}]}}`
	r := translateIngressFrom(t, platform.GKE, platform.EKS, nil, gkeIngressOn, ing)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("class-less from GKE: wrote %q, want external", got)
	}
	if p := patchFor(r, "Ingress", "web"); p == nil || opAt(p, "/spec/ingressClassName") == nil || opAt(p, "/spec/ingressClassName").Value != "alb" {
		t.Errorf("class-less from GKE: not given EKS's class: %+v", p)
	}
	r = translateIngress(t, platform.EKS, platform.GKE, nil, ing)
	if p := patchFor(r, "Ingress", "web"); p != nil {
		t.Errorf("class-less from EKS with no default class: changed %+v", p)
	}
	// GKE would serve it as external, so its exposure is asked, never left to that default
	if d := asked(r, "ingress-exposure/shop/web"); len(d) != 1 {
		t.Errorf("class-less from EKS with no default class: decisions %+v", r.Decisions)
	}
	// with the LBC's IngressClass marked default, the class-less Ingress is the LBC's and moves
	def := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb, annotations: {ingressclass.kubernetes.io/is-default-class: "true"}}, spec: {controller: ingress.k8s.aws/alb}}`
	lbc := `{apiVersion: apps/v1, kind: Deployment, metadata: {name: lbc, namespace: kube-system}, spec: {template: {spec: {containers: [{name: c, image: "public.ecr.aws/eks/aws-load-balancer-controller:v2.13.0"}]}}}}`
	r = translateIngress(t, platform.EKS, platform.GKE, nil, def, ing, lbc)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("class-less from EKS with the default class alb: wrote %q, want internal", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
