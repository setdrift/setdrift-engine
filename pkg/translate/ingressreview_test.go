// tests the Ingress controller rules a review of the first pass found too loose, each expectation from the controller's source at a pinned tag

package translate

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/platform"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// moved tells if a translation gave an Ingress another class, by ingressClassName or the class annotation
func moved(r *Result, name string) bool {
	p := patchFor(r, "Ingress", name)
	if p == nil {
		return false
	}
	for _, op := range p.Ops {
		if op.Op == "add" && (op.Path == "/spec/ingressClassName" || op.Path == "/metadata/annotations/kubernetes.io~1ingress.class") {
			return true
		}
	}
	return false
}

// check that ingress-gce serves no Ingress by its ingressClassName, so one naming gce or gce-internal there with no annotation isn't GKE's and isn't moved as public
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L339-L344, class "" is GCE only with a nil ingressClassName, and the annotation alone names a class
func TestGKEIngressClassNameNotServed(t *testing.T) {
	for _, cls := range []string{"gce", "gce-internal"} {
		r := translateIngress(t, platform.GKE, platform.EKS, nil, `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {ingressClassName: `+cls+`, rules: [{host: shop.acme.com}]}}`)
		if moved(r, "web") || written(t, r, "web") != "" {
			t.Errorf("ingressClassName %s from GKE: moved %+v", cls, patchFor(r, "Ingress", "web"))
		}
	}
}

// check that IngressClassParams the export doesn't hold are asked about even when no Ingress sets a scheme, their spec.scheme comes before everything
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L151
func TestLBCUnseenParamsNoScheme(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {ingressClassName: alb-internal, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, lbcClass, ing)
	if got := written(t, r, "web"); got != "" {
		t.Errorf("wrote %q, want nothing until decided", got)
	}
	if d := asked(r, "ingress-group/shop/web"); len(d) != 1 || !strings.Contains(d[0].What, "IngressClassParams internal") {
		t.Errorf("decisions %+v", r.Decisions)
	}
}

// check that each IngressGroup on a class is its own decision, naming its own reasons, not one decision for the class
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L268-L291, each group builds its own load balancer
func TestLBCDecisionPerGroup(t *testing.T) {
	member := func(name, group string) string {
		return `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: ` + name + `, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: ` + group + `, alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: alb-internal, rules: [{host: ` + name + `.acme.com}]}}`
	}
	r := translateIngress(t, platform.EKS, platform.GKE, nil, lbcClass, member("web", "front"), member("api", "back"))
	for _, g := range []string{"front", "back"} {
		if d := asked(r, "ingress-group/"+g); len(d) != 1 || !strings.Contains(d[0].What, "IngressGroup "+g) {
			t.Errorf("group %s: decisions %+v", g, r.Decisions)
		}
	}
	if d := asked(r, "ingress-class/"); len(d) != 0 {
		t.Errorf("a class decision for LBC groups: %+v", d)
	}
}

// check that AGIC serves its annotation only as azure/application-gateway, and an IngressClass only with its controller and its configured name, azure-application-gateway by default
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/k8scontext/context.go#L953-L975
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/environment/environment.go#L121-L125
func TestAGICClassMatching(t *testing.T) {
	other := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: appgw-other}, spec: {controller: azure/application-gateway}}`
	byName := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {appgw.ingress.kubernetes.io/use-private-ip: "true"}}, spec: {ingressClassName: appgw-other, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.AKS, platform.EKS, nil, other, byName)
	if moved(r, "web") {
		t.Errorf("an IngressClass of AGIC's controller under another name: moved %+v", patchFor(r, "Ingress", "web"))
	}
	byAnn := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: azure-application-gateway, appgw.ingress.kubernetes.io/use-private-ip: "true"}}, spec: {rules: [{host: shop.acme.com}]}}`
	r = translateIngress(t, platform.AKS, platform.EKS, nil, byAnn)
	if moved(r, "web") {
		t.Errorf("the annotation azure-application-gateway: moved %+v", patchFor(r, "Ingress", "web"))
	}
	own := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: azure-application-gateway}, spec: {controller: azure/application-gateway}}`
	r = translateIngress(t, platform.AKS, platform.EKS, nil, own, strings.Replace(byName, "appgw-other", "azure-application-gateway", 1))
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("its own IngressClass: wrote %q, want internal", got)
	}
}

// check that an empty class annotation keeps an Ingress from the LBC, which matches the annotation before ingressClassName
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L234-L245
func TestLBCEmptyClassAnnotation(t *testing.T) {
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: "", alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, ing)
	if moved(r, "web") {
		t.Errorf("an empty class annotation: moved %+v", patchFor(r, "Ingress", "web"))
	}
}

// check that gce-regional-external is GKE's, and asked about, since ingress-gce serves it only with its regional external flag on
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/annotations/ingress.go#L62-L66
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L349-L350
func TestGKERegionalExternal(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce-regional-external}}, spec: {rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.GKE, platform.EKS, nil, ing)
	if d := asked(r, "ingress-class/gce-regional-external"); len(d) != 1 || written(t, r, "web") != "" {
		t.Errorf("decisions %+v, wrote %q", r.Decisions, written(t, r, "web"))
	}
	r = translateIngress(t, platform.GKE, platform.EKS, []Decision{{Feature: "ingress-class/gce-regional-external", Choose: External}}, ing)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("decided external: wrote %q", got)
	}
}

// check that a class-less Ingress with several IngressClasses marked default is asked about, the LBC refuses it then
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L55-L72
func TestSeveralDefaultClasses(t *testing.T) {
	def := func(name string) string {
		return `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: ` + name + `, annotations: {ingressclass.kubernetes.io/is-default-class: "true"}}, spec: {controller: ingress.k8s.aws/alb}}`
	}
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, def("alb"), def("alb-b"), ing)
	if got := written(t, r, "web"); got != "" {
		t.Errorf("wrote %q, want nothing until decided", got)
	}
	if d := asked(r, "ingress-"); len(d) != 1 || !strings.Contains(d[0].What, "Several IngressClasses are marked default") {
		t.Errorf("decisions %+v", r.Decisions)
	}
}

// check that an LBC Ingress and an Auto Mode Ingress in groups of the same name aren't one group, each controller groups its own
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L259, only Ingresses of its own controller are its
// Auto Mode's group comes from its IngressClassParams' group.name, https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingressclassparams_reference read 2026-12-29
func TestLBCAutoModeGroupsApart(t *testing.T) {
	lbc := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	auto := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: auto}, spec: {controller: eks.amazonaws.com/alb, parameters: {apiGroup: eks.amazonaws.com, kind: IngressClassParams, name: auto}}}`
	params := `{apiVersion: eks.amazonaws.com/v1, kind: IngressClassParams, metadata: {name: auto}, spec: {group: {name: shop}}}`
	web := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop, alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: alb, rules: [{host: web.acme.com}]}}`
	api := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: api, namespace: shop}, spec: {ingressClassName: auto, rules: [{host: api.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, lbc, auto, params, web, api)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("web: wrote %q, want external", got)
	}
	if got := written(t, r, "api"); got != "internal" {
		t.Errorf("api, Auto Mode's: wrote %q, want internal", got)
	}
}

// check that EKS Auto Mode doesn't group Ingresses by the group.name annotation, so each is its own load balancer with its own scheme
// fact, from the Ingress annotations table of https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingress_annotations read 2026-12-29,
// alb.ingress.kubernetes.io/group.name is "Not supported, Specify groups in IngressClassParams only"
func TestAutoModeGroupFromParamsOnly(t *testing.T) {
	auto := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: auto}, spec: {controller: eks.amazonaws.com/alb}}`
	web := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop, alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: auto, rules: [{host: web.acme.com}]}}`
	api := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: api, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop}}, spec: {ingressClassName: auto, rules: [{host: api.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, auto, web, api)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("web: wrote %q, want external", got)
	}
	if got := written(t, r, "api"); got != "internal" {
		t.Errorf("api: wrote %q, want internal, the annotation doesn't put it in web's group", got)
	}
	if d := asked(r, "ingress-group/"); len(d) != 0 {
		t.Errorf("decisions %+v", d)
	}
}

// check that a scheme the export can't confirm doesn't count toward a conflict, so the decision names the unseen params instead of a certain conflict
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167, the params' scheme comes before the annotation
func TestLBCConflictNeedsKnownSchemes(t *testing.T) {
	plain := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	web := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop, alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: alb, rules: [{host: web.acme.com}]}}`
	api := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: api, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop, alb.ingress.kubernetes.io/scheme: internal}}, spec: {ingressClassName: alb-internal, rules: [{host: api.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, plain, lbcClass, web, api)
	d := asked(r, "ingress-group/shop")
	if len(d) != 1 || strings.Contains(d[0].What, "conflict") || !strings.Contains(d[0].What, "IngressClassParams internal") {
		t.Errorf("decisions %+v", r.Decisions)
	}
}

// check that an Ingress naming an NginxIngressController's class reads by that controller when the export doesn't hold the IngressClass it makes
// the controller's spec.ingressClassName is both the IngressClass it creates and NGINX's --ingress-class
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/nginx_ingress_controller.go#L531-L565
func TestAppRoutingClassByNginxController(t *testing.T) {
	nic := `{apiVersion: approuting.kubernetes.azure.com/v1alpha1, kind: NginxIngressController, metadata: {name: nginx-internal}, spec: {ingressClassName: nginx-internal, controllerNamePrefix: nginx-internal, loadBalancerAnnotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {ingressClassName: nginx-internal, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.AKS, platform.EKS, nil, nic, ing)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("wrote %q, want internal", got)
	}
}

// check that a class-less EKS Ingress marked internal isn't left class-less for GKE, which serves it as external, but asked about, and moved as decided
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L339-L344, GKE serves an Ingress with no class as an external load balancer
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L265, the LBC may serve it with --ingress-class empty, a flag the export can't show
func TestClasslessIngressTargetPublic(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: internal}}, spec: {rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, ing)
	if moved(r, "web") {
		t.Errorf("moved before a decision: %+v", patchFor(r, "Ingress", "web"))
	}
	if d := asked(r, "ingress-exposure/shop/web"); len(d) != 1 || !strings.Contains(d[0].What, "names no class") {
		t.Errorf("decisions %+v", r.Decisions)
	}
	r = translateIngress(t, platform.EKS, platform.GKE, []Decision{{Feature: "ingress-exposure/shop/web", Choose: Internal}}, ing)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("decided internal: wrote %q", got)
	}
}

// check that an Application Gateway for Containers Ingress named by the class annotation moves, azure-alb-external as public and azure-alb-internal as internal
// https://learn.microsoft.com/azure/application-gateway/for-containers/private-ingress#frontend-types read 2026-12-29, the Ingress API takes the class by the kubernetes.io/ingress.class annotation,
// azure-alb-external makes a frontend with a public IP address and azure-alb-internal one with none, reached only through private endpoints
func TestAGCClassAnnotation(t *testing.T) {
	for cls, want := range map[string]string{"azure-alb-external": "external", "azure-alb-internal": "internal"} {
		ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: ` + cls + `}}, spec: {rules: [{host: shop.acme.com}]}}`
		r := translateIngress(t, platform.AKS, platform.GKE, nil, ing)
		if got := written(t, r, "web"); got != want {
			t.Errorf("%s: wrote %q, want %s, decisions %+v", cls, got, want, r.Decisions)
		}
	}
}

// check that an LBC IngressGroup and an Auto Mode IngressGroup of the same name are two decisions, so an answer for one isn't applied to the other
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L259, each controller groups only its own Ingresses
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingressclassparams_reference read 2026-12-29, Auto Mode's group is its IngressClassParams' group.name
func TestAutoModeGroupDecisionApart(t *testing.T) {
	lbc := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	auto := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: auto}, spec: {controller: eks.amazonaws.com/alb, parameters: {apiGroup: eks.amazonaws.com, kind: IngressClassParams, name: auto}}}`
	params := `{apiVersion: eks.amazonaws.com/v1, kind: IngressClassParams, metadata: {name: auto}, spec: {group: {name: shop}}}`
	ing := func(name, cls, scheme string) string {
		return `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: ` + name + `, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: shop, alb.ingress.kubernetes.io/scheme: ` + scheme + `}}, spec: {ingressClassName: ` + cls + `, rules: [{host: ` + name + `.acme.com}]}}`
	}
	docs := []string{lbc, auto, params, ing("web", "alb", "internet-facing"), ing("api", "alb", "internal"), ing("admin", "auto", "internal"), ing("shop", "auto", "internet-facing")}
	r := translateIngress(t, platform.EKS, platform.GKE, nil, docs...)
	lb, am := asked(r, "ingress-group/shop"), asked(r, "ingress-group/eks.amazonaws.com/alb/shop")
	if len(lb) != 1 || len(am) != 1 || lb[0].Basis == am[0].Basis {
		t.Fatalf("decisions %+v", r.Decisions)
	}
	r = translateIngress(t, platform.EKS, platform.GKE, []Decision{{Feature: "ingress-group/shop", Choose: External}}, docs...)
	if got := written(t, r, "admin"); got != "" {
		t.Errorf("admin, Auto Mode's: wrote %q from the LBC group's answer", got)
	}
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("web: wrote %q, want external as decided", got)
	}
}

// check that an empty scheme annotation is a scheme the LBC refuses, so it builds no load balancer, not one with the default scheme
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167, any value but internal or internet-facing is "unknown scheme"
func TestLBCEmptySchemeRefused(t *testing.T) {
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/scheme: ""}}, spec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, ing)
	if got := written(t, r, "web"); got != "" {
		t.Errorf("wrote %q, want nothing, the source builds no load balancer", got)
	}
	if d := asked(r, "ingress-group/shop/web"); len(d) != 1 || !strings.Contains(d[0].What, "builds no load balancer") {
		t.Errorf("decisions %+v", r.Decisions)
	}
}

// check that a group.name the LBC rejects, an empty one or one off its pattern, builds no load balancer, rather than the Ingress's own implicit group or a group of that name
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L31, the pattern ^([a-z0-9][-a-z0-9.]*)?[a-z0-9]$ and at most 63 characters
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L280-L284 and #L354-L362, any other name is errInvalidIngressGroup
func TestLBCEmptyGroupRefused(t *testing.T) {
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb}, spec: {controller: ingress.k8s.aws/alb}}`
	ing := func(group string) string {
		return `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: "` + group + `", alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: alb, rules: [{host: shop.acme.com}]}}`
	}
	for _, g := range []string{"", "Shop", "shop_web", "-shop", strings.Repeat("a", 64)} {
		r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, ing(g))
		if got := written(t, r, "web"); got != "" {
			t.Errorf("%q: wrote %q, want nothing, the source builds no load balancer", g, got)
		}
		if d := asked(r, "ingress-group/shop/web"); len(d) != 1 || !strings.Contains(d[0].What, "invalid alb.ingress.kubernetes.io/group.name") || !strings.Contains(d[0].What, "nothing to carry over") {
			t.Errorf("%q: decisions %+v", g, r.Decisions)
		}
	}
	// a name it takes is a group
	if r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, ing("shop.web-1")); written(t, r, "web") != "external" {
		t.Errorf("shop.web-1: decisions %+v", r.Decisions)
	}
	// without the IngressClass in the export its params may set a group, which comes before the annotation, so it isn't certain
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L271-L278
	r := translateIngress(t, platform.EKS, platform.GKE, nil, ing("Shop"))
	if d := asked(r, "ingress-group/shop/web"); len(d) != 1 || !strings.Contains(d[0].What, "unless its class's IngressClassParams set a group") || strings.Contains(d[0].What, "nothing to carry over") {
		t.Errorf("class not exported: decisions %+v", r.Decisions)
	}
}

// check that Auto Mode, which doesn't read the group.name annotation, isn't refused for an empty one
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingress_annotations read 2026-12-29, group.name is "Not supported"
func TestAutoModeEmptyGroupIgnored(t *testing.T) {
	auto := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: auto}, spec: {controller: eks.amazonaws.com/alb}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {alb.ingress.kubernetes.io/group.name: "", alb.ingress.kubernetes.io/scheme: internet-facing}}, spec: {ingressClassName: auto, rules: [{host: shop.acme.com}]}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, auto, ing)
	if got := written(t, r, "web"); got != "external" || len(r.Decisions) != 0 {
		t.Errorf("wrote %q, decisions %+v", got, r.Decisions)
	}
}

// check that the Ingress decisions name what they're about for people
func TestIngressDecisionSubjects(t *testing.T) {
	for feature, want := range map[string]string{
		"ingress-group/shop":                       "IngressGroup shop",
		"ingress-group/shop/web":                   "Ingress shop/web",
		"ingress-group/eks.amazonaws.com/alb/shop": "IngressGroup shop of eks.amazonaws.com/alb",
		"ingress-class/azure/application-gateway":  "the Ingresses of class azure/application-gateway",
		"ingress-exposure/shop/web":                "Ingress shop/web's exposure",
	} {
		if got := (Decision{Feature: feature}).Subject(); got != want {
			t.Errorf("%s: %q, want %q", feature, got, want)
		}
	}
}

// check that a class-less GKE Ingress is external only while the HttpLoadBalancing add-on runs ingress-gce, served by nothing with it off, and asked about, internal by default, when the export didn't read the cloud
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L333-L354, ingress-gce serves a class-less Ingress, only where it runs
// https://cloud.google.com/kubernetes-engine/docs/how-to/load-balance-ingress read 2026-12-29, GKE runs it as the HttpLoadBalancing add-on, which can be turned off
func TestGKEClasslessNeedsAddon(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {rules: [{host: shop.acme.com}]}}`
	off := Source{Addons: []string{"horizontalPodAutoscaling"}, AddonsRead: true}
	r := translateIngressFrom(t, platform.GKE, platform.EKS, nil, off, ing)
	if moved(r, "web") || len(asked(r, "ingress-")) != 0 {
		t.Errorf("add-on off: moved %+v, decisions %+v", patchFor(r, "Ingress", "web"), r.Decisions)
	}
	r = translateIngressFrom(t, platform.GKE, platform.EKS, nil, gkeIngressOn, ing)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("add-on on: wrote %q, want external", got)
	}
	// without the inventory the add-on can't be read, so it isn't proven public, and it's written internal by default, listed to override
	r = translateIngress(t, platform.GKE, platform.EKS, nil, ing)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("no inventory: wrote %q, want internal by default", got)
	}
	if d := decisionFor(r, "ingress-exposure/shop/web"); d == nil || d.Default != Internal || !strings.Contains(d.What, "httpLoadBalancing add-on") || !strings.Contains(d.What, "written internal on EKS by default") {
		t.Errorf("no inventory: decisions %+v", r.Decisions)
	}
	r = translateIngress(t, platform.GKE, platform.EKS, []Decision{{Feature: "ingress-exposure/shop/web", Choose: External}}, ing)
	if got := written(t, r, "web"); got != "external" {
		t.Errorf("no inventory, decided external: wrote %q", got)
	}
}

// check that the shape reads the GKE add-ons only from a cloud inventory whose cluster read went through
func TestShapeGKEAddons(t *testing.T) {
	read := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Gcp: &snapshotv1alpha1.GcpInventory{KubernetesVersion: "1.33.5-gke.1000", Addons: []string{"httpLoadBalancing"}}}}
	if sh := ShapeOf(read); !sh.AddonsRead || !slices.Contains(sh.Addons, "httpLoadBalancing") {
		t.Errorf("read: %+v", sh)
	}
	for name, s := range map[string]*snapshotv1alpha1.Snapshot{"no inventory": {}, "no cluster read": {Inventory: &snapshotv1alpha1.Inventory{Gcp: &snapshotv1alpha1.GcpInventory{ProjectId: "shop"}}}} {
		if ShapeOf(s).AddonsRead {
			t.Errorf("%s: add-ons read", name)
		}
	}
}

// check that an Ingress of class gce gets the add-on rule too, unserved with HttpLoadBalancing off, external with it on, and internal by default without the inventory
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L333-L354, class gce is served only where ingress-gce runs
// https://cloud.google.com/kubernetes-engine/docs/how-to/load-balance-ingress read 2026-12-29, GKE runs it as the HttpLoadBalancing add-on
func TestGKEClassNeedsAddon(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}, spec: {rules: [{host: shop.acme.com}]}}`
	r := translateIngressFrom(t, platform.GKE, platform.EKS, nil, Source{AddonsRead: true}, ing)
	if moved(r, "web") || len(r.Decisions) != 0 {
		t.Errorf("add-on off: moved %+v, decisions %+v", patchFor(r, "Ingress", "web"), r.Decisions)
	}
	if got := written(t, translateIngressFrom(t, platform.GKE, platform.EKS, nil, gkeIngressOn, ing), "web"); got != "external" {
		t.Errorf("add-on on: wrote %q, want external", got)
	}
	r = translateIngress(t, platform.GKE, platform.EKS, nil, ing)
	if got := written(t, r, "web"); got != "internal" {
		t.Errorf("no inventory: wrote %q, want internal by default", got)
	}
	if d := decisionFor(r, "ingress-exposure/shop/web"); d == nil || d.Default != Internal {
		t.Errorf("no inventory: decisions %+v", r.Decisions)
	}
	// gce-internal is internal whether or not the add-on runs, so theres nothing to ask
	internal := strings.Replace(ing, "ingress.class: gce}", "ingress.class: gce-internal}", 1)
	if r = translateIngress(t, platform.GKE, platform.EKS, nil, internal); written(t, r, "web") != "internal" || len(r.Decisions) != 0 {
		t.Errorf("gce-internal: wrote %q, decisions %+v", written(t, r, "web"), r.Decisions)
	}
}

// check that within GKE an Ingress of ingress-gce stays as it is without the cloud inventory, the add-on decision is only for a move to another cloud
func TestGKEToGKEAddonUnread(t *testing.T) {
	prof := profile(t, "target:\n  platform: gke\n  region: us-central1\n")
	for _, ann := range []string{"", "{kubernetes.io/ingress.class: gce}"} {
		meta := "{name: web, namespace: shop}"
		if ann != "" {
			meta = "{name: web, namespace: shop, annotations: " + ann + "}"
		}
		ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: ` + meta + `, spec: {rules: [{host: shop.acme.com}]}}`
		r := translateIngressFrom(t, platform.GKE, platform.GKE, nil, Source{Profile: prof}, ing)
		if p := patchFor(r, "Ingress", "web"); p != nil || decisionFor(r, "ingress-exposure/shop/web") != nil {
			t.Errorf("%q: changed %+v, decisions %+v", ann, p, r.Decisions)
		}
	}
}

// check that the README names the class an annotation gave, not none
func TestIngressWhyNamesAnnotationClass(t *testing.T) {
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop, annotations: {kubernetes.io/ingress.class: gce}}, spec: {rules: [{host: shop.acme.com}]}}`
	for name, src := range map[string]Source{"add-on on": gkeIngressOn, "no inventory": {}} {
		p := patchFor(translateIngressFrom(t, platform.GKE, platform.EKS, nil, src, ing), "Ingress", "web")
		if p == nil || !strings.Contains(strings.Join(p.Why, " "), "from class gce to") {
			t.Errorf("%s: %+v", name, p)
		}
	}
}

// check that IngressClassParams setting a group name the LBC rejects build no load balancer, the CRD takes any name, and Auto Mode, whose rules for names aren't documented, is asked about
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L271-L278, validateGroupName runs on the params' group
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#ingress-reference read 2026-12-29, Auto Mode's group.name, no rule for its value
func TestLBCParamsGroupInvalid(t *testing.T) {
	cls := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: alb-shop}, spec: {controller: ingress.k8s.aws/alb, parameters: {apiGroup: elbv2.k8s.aws, kind: IngressClassParams, name: shop}}}`
	ing := `{apiVersion: networking.k8s.io/v1, kind: Ingress, metadata: {name: web, namespace: shop}, spec: {ingressClassName: alb-shop, rules: [{host: shop.acme.com}]}}`
	for _, g := range []string{"Shop_A", ""} {
		params := `{apiVersion: elbv2.k8s.aws/v1beta1, kind: IngressClassParams, metadata: {name: shop}, spec: {scheme: internet-facing, group: {name: "` + g + `"}}}`
		r := translateIngress(t, platform.EKS, platform.GKE, nil, cls, params, ing)
		if got := written(t, r, "web"); got != "" {
			t.Errorf("%q: wrote %q, want nothing", g, got)
		}
		if d := asked(r, "ingress-group/shop/web"); len(d) != 1 || !strings.Contains(d[0].What, "invalid group.name") || !strings.Contains(d[0].What, "nothing to carry over") {
			t.Errorf("%q: decisions %+v", g, r.Decisions)
		}
	}
	auto := `{apiVersion: networking.k8s.io/v1, kind: IngressClass, metadata: {name: auto}, spec: {controller: eks.amazonaws.com/alb, parameters: {apiGroup: eks.amazonaws.com, kind: IngressClassParams, name: auto}}}`
	params := `{apiVersion: eks.amazonaws.com/v1, kind: IngressClassParams, metadata: {name: auto}, spec: {scheme: internet-facing, group: {name: Shop_A}}}`
	r := translateIngress(t, platform.EKS, platform.GKE, nil, auto, params, strings.Replace(ing, "alb-shop", "auto", 1))
	if d := asked(r, "ingress-group/shop/web"); written(t, r, "web") != "" || len(d) != 1 || !strings.Contains(d[0].What, "Auto Mode's docs don't say") || strings.Contains(d[0].What, "nothing to carry over") {
		t.Errorf("Auto Mode: decisions %+v", r.Decisions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
