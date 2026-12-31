// tests keep-source never changes a Service's, Ingress's or Gateway's exposure, either way, from each cloud to each cloud, with its class or the class's params missing from the export or there
// a source its objects show public stays public, one they show internal stays internal, and one they can't show stays as the source has it within one cloud, and is never made public across clouds
// every case asserts, a decision with no keep-source answered as a person who knows the source would, and the table fails if one doesn't; the keys a self-managed Gateway's controller may copy are TestExposureRuleTableGenerated's

package translate

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// keepCase is one source object with the objects of the export its controller reads, and the exposure its objects show, none for no load balancer, empty when they can't show it for certain
type keepCase struct {
	name  string
	objs  []*unstructured.Unstructured
	shows string
}

// the IngressClass states an Ingress is walked in, its IngressClass missing from the export, there with no params, there naming params the export doesn't hold, or there with its params, which set the scheme
const (
	classMissing       = "class missing"
	classPlain         = "class with no params"
	classParamsMissing = "class params missing"
	classParamsIn      = "class params internal"
	classParamsOut     = "class params internet-facing"
)

// keepCases gives back the Services, Ingresses and Gateways of cloud from that the table walks, internal, public, no load balancer and not known, each Ingress with its IngressClass in every state
// lbcScheme is the Load Balancer Controller's default scheme, read internal, internet-facing or not at all
func keepCases(t *testing.T, from platform.Distribution, lbcScheme string) []keepCase {
	t.Helper()
	ing := func(name, md, spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: networking.k8s.io/v1\nkind: Ingress\nmetadata: {name: "+name+", namespace: shop"+md+"}\nspec: {"+spec+"defaultBackend: {service: {name: shop, port: {number: 80}}}}")
	}
	svcOf := func(typ, md, spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: v1\nkind: Service\nmetadata: {name: shop, namespace: shop"+md+"}\nspec: {type: "+typ+", "+spec+"ports: [{port: 80}]}")
	}
	svc := func(md, spec string) *unstructured.Unstructured { return svcOf("LoadBalancer", md, spec) }
	gateway := func(cls, spec string) *unstructured.Unstructured {
		return u(t, "apiVersion: gateway.networking.k8s.io/v1\nkind: Gateway\nmetadata: {name: shop, namespace: shop}\nspec: {gatewayClassName: "+cls+", "+spec+"listeners: [{name: http, port: 80, protocol: HTTP}]}")
	}
	// class gives back an IngressClass of a controller in a state, and the params it loads where the export holds them, of the params group
	class := func(name, ctl, group, state string) []*unstructured.Unstructured {
		ref := ", parameters: {apiGroup: " + group + ", kind: IngressClassParams, name: shared}"
		params := func(scheme string) *unstructured.Unstructured {
			return u(t, "apiVersion: "+group+"/v1beta1\nkind: IngressClassParams\nmetadata: {name: shared}\nspec: {scheme: "+scheme+"}")
		}
		ic := func(ref string) *unstructured.Unstructured {
			return u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: "+name+"}\nspec: {controller: "+ctl+ref+"}")
		}
		switch state {
		case classPlain:
			return []*unstructured.Unstructured{ic("")}
		case classParamsMissing:
			return []*unstructured.Unstructured{ic(ref)}
		case classParamsIn:
			return []*unstructured.Unstructured{ic(ref), params("internal")}
		case classParamsOut:
			return []*unstructured.Unstructured{ic(ref), params("internet-facing")}
		}
		return nil
	}
	var cases []keepCase
	add := func(name, shows string, o *unstructured.Unstructured, extra ...*unstructured.Unstructured) {
		cases = append(cases, keepCase{name, append([]*unstructured.Unstructured{o}, extra...), shows})
	}
	switch from {
	case platform.EKS:
		// the Load Balancer Controller builds by its default scheme where none is set, internal unless its flag says otherwise, which an export may not show
		dflt := map[string]string{"": Internal, "internal": Internal, "internet-facing": External, capability.SchemeUnread: ""}[lbcScheme]
		schemes := []struct{ md, shows string }{{", annotations: {alb.ingress.kubernetes.io/scheme: internal}", Internal}, {", annotations: {alb.ingress.kubernetes.io/scheme: internet-facing}", External}, {"", dflt}}
		for _, state := range []string{classMissing, classPlain, classParamsMissing, classParamsIn, classParamsOut} {
			for _, sc := range schemes {
				shows := sc.shows
				switch state {
				// params the export doesn't hold may set the scheme over the annotation
				case classParamsMissing:
					shows = ""
				// params that set the scheme win over the annotation
				case classParamsIn:
					shows = Internal
				case classParamsOut:
					shows = External
				}
				add("Ingress alb, "+state+sc.md, shows, ing("shop", sc.md, "ingressClassName: alb, "), class("alb", "ingress.k8s.aws/alb", "elbv2.k8s.aws", state)...)
			}
		}
		// Auto Mode's IngressClass, whose params set the scheme, and whose own default the Load Balancer Controller's flag doesn't change
		for _, state := range []string{classParamsIn, classParamsOut} {
			add("Ingress Auto Mode alb, "+state, map[string]string{classParamsIn: Internal, classParamsOut: External}[state], ing("shop", "", "ingressClassName: alb-auto, "), class("alb-auto", "eks.amazonaws.com/alb", "eks.amazonaws.com", state)...)
		}
		// another Ingress of the same class, which a profile may set
		add("Ingress alb with another Ingress, internal", Internal, ing("shop", schemes[0].md, "ingressClassName: alb, "), append(class("alb", "ingress.k8s.aws/alb", "elbv2.k8s.aws", classPlain), ing("other", schemes[0].md, "ingressClassName: alb, "))...)
		add("Service nlb internal", Internal, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}", "loadBalancerClass: service.k8s.aws/nlb, "))
		add("Service nlb internet-facing", External, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing}", "loadBalancerClass: service.k8s.aws/nlb, "))
		add("Service nlb no scheme", dflt, svc("", "loadBalancerClass: service.k8s.aws/nlb, "))
		// Auto Mode's class builds internal where nothing says otherwise, whatever the Load Balancer Controller's flag
		add("Service Auto Mode nlb internal", Internal, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}", "loadBalancerClass: eks.amazonaws.com/nlb, "))
		add("Service Auto Mode nlb internet-facing", External, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing}", "loadBalancerClass: eks.amazonaws.com/nlb, "))
		add("Service Auto Mode nlb no scheme", Internal, svc("", "loadBalancerClass: eks.amazonaws.com/nlb, "))
		// naming no class, the legacy provider builds it, which reads only aws-load-balancer-internal
		add("Service classless, aws-load-balancer-internal", Internal, svc(`, annotations: {service.beta.kubernetes.io/aws-load-balancer-internal: "true"}`, ""))
		add("Service classless, nothing set", External, svc("", ""))
		// a type the Load Balancer Controller serves, by its own scheme
		add("Service type external, internal", Internal, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-type: external, service.beta.kubernetes.io/aws-load-balancer-scheme: internal}", ""))
		add("Service type nlb-ip, internet-facing", External, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-type: nlb-ip, service.beta.kubernetes.io/aws-load-balancer-scheme: internet-facing}", ""))
		add("Service type external, no scheme", dflt, svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-type: external}", ""))
	case platform.AKS:
		for _, state := range []string{classMissing, classPlain} {
			add("Ingress azure-alb-internal, "+state, Internal, ing("shop", "", "ingressClassName: azure-alb-internal, "), class("azure-alb-internal", "alb.networking.azure.io/alb-controller", "", state)...)
			add("Ingress azure-alb-external, "+state, External, ing("shop", "", "ingressClassName: azure-alb-external, "), class("azure-alb-external", "alb.networking.azure.io/alb-controller", "", state)...)
		}
		// application routing, whose NginxIngressController's loadBalancerAnnotations decide
		nic := func(ann string) *unstructured.Unstructured {
			return u(t, "apiVersion: approuting.kubernetes.azure.com/v1alpha1\nkind: NginxIngressController\nmetadata: {name: default}\nspec: {ingressClassName: webapprouting.kubernetes.azure.com, controllerNamePrefix: nginx"+ann+"}")
		}
		appClass := u(t, "apiVersion: networking.k8s.io/v1\nkind: IngressClass\nmetadata: {name: webapprouting.kubernetes.azure.com}\nspec: {controller: webapprouting.kubernetes.azure.com/nginx}")
		add("Ingress app routing, internal", Internal, ing("shop", "", "ingressClassName: webapprouting.kubernetes.azure.com, "), appClass, nic(`, loadBalancerAnnotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}`))
		add("Ingress app routing, public", External, ing("shop", "", "ingressClassName: webapprouting.kubernetes.azure.com, "), appClass, nic(""))
		add("Service internal", Internal, svc(`, annotations: {service.beta.kubernetes.io/azure-load-balancer-internal: "true"}`, ""))
		add("Service public", External, svc("", ""))
	case platform.GKE:
		add("Ingress gce-internal", Internal, ing("shop", ", annotations: {kubernetes.io/ingress.class: gce-internal}", ""))
		// ingress-gce serves gce only while the cluster's HttpLoadBalancing add-on is on, which an export without --cloud doesn't show
		add("Ingress gce", "", ing("shop", ", annotations: {kubernetes.io/ingress.class: gce}", ""))
		// ingress-gce reads its class only from the annotation
		add("Ingress by spec.ingressClassName", "", ing("shop", "", "ingressClassName: gce-internal, "))
		add("Service internal", Internal, svc(", annotations: {networking.gke.io/load-balancer-type: Internal}", ""))
		add("Service public", External, svc("", ""))
		add("Service l4 regional internal", Internal, svc("", "loadBalancerClass: networking.gke.io/l4-regional-internal, "))
		add("Service l4 regional external", External, svc("", "loadBalancerClass: networking.gke.io/l4-regional-external, "))
	}
	// on every cloud, Services with no load balancer, and classes no cloud knows, which nothing SetDrift reads shows
	add("Service ClusterIP", exposureNone, svcOf("ClusterIP", "", ""))
	add("Service NodePort", exposureNone, svcOf("NodePort", "", ""))
	add("Service class example.com/lb", "", svc("", "loadBalancerClass: example.com/lb, "))
	add("Service class example.com/lb, aws scheme internal", "", svc(", annotations: {service.beta.kubernetes.io/aws-load-balancer-scheme: internal}", "loadBalancerClass: example.com/lb, "))
	add("Ingress class nginx", "", ing("shop", "", "ingressClassName: nginx, "))
	add("Ingress annotation traefik", "", ing("shop", ", annotations: {kubernetes.io/ingress.class: traefik}", ""))
	add("Ingress no class", "", ing("shop", "", ""))
	// a self-managed Gateway's controller may make its own Service, which SetDrift can't show, the keys it may copy are TestExposureRuleTableGenerated's, so here only one with none
	add("Gateway acme-gw", "", gateway("acme-gw", ""))
	// the cloud's own GatewayClasses, by the docs table below
	for _, cls := range slices.Sorted(maps.Keys(keepGatewayClasses[from])) {
		add("Gateway "+cls, map[string]string{builtPublic: External, builtInternal: Internal}[keepGatewayClasses[from][cls]], gateway(cls, ""))
	}
	return cases
}

// keepShape is one target profile a case is walked with besides its variant, the ingress block of its target and the sets of its objects, by key
type keepShape struct {
	ingress string
	objects map[string]map[string]string
}

// keepShapes gives back the profile shapes a case is walked with: nothing, a label, the target's public spelling, and every set a target profile can make that the exposure, or an Ingress's controller, is read from
// with an Ingress label beside each set of what its controller reads, so the Ingress itself is changed too, which is what reaches keep-source's stop within one cloud
func keepShapes(m *capability.Map, to platform.Distribution, c keepCase) []keepShape {
	o := c.objs[0]
	key := objectKey(o)
	label := map[string]string{"metadata.labels.team": "shop"}
	one := func(k string, set map[string]string) map[string]map[string]string {
		return map[string]map[string]string{k: set}
	}
	shapes := []keepShape{{}, {objects: one(key, label)}}
	tr := m.For(to).Translate
	switch {
	case isService(o):
		if pub := tr.LoadBalancer.External; len(pub) > 0 {
			shapes = append(shapes, keepShape{objects: one(key, prefixed(pub))})
		}
		typ, _, _ := unstructured.NestedString(o.Object, "spec", "type")
		if typ != "LoadBalancer" {
			shapes = append(shapes, keepShape{objects: one(key, map[string]string{"spec.type": "LoadBalancer"})})
			break
		}
		// the target's class that builds public where it has one, else any
		classes := slices.Sorted(maps.Keys(tr.LoadBalancer.ClassDefaults))
		slices.SortStableFunc(classes, func(a, b string) int {
			return map[bool]int{true: 0, false: 1}[tr.LoadBalancer.ClassDefaults[a] == External] - map[bool]int{true: 0, false: 1}[tr.LoadBalancer.ClassDefaults[b] == External]
		})
		if len(classes) > 0 {
			shapes = append(shapes, keepShape{objects: one(key, map[string]string{"spec.loadBalancerClass": classes[0]})})
		}
	case isIngress(o):
		if pub := tr.Ingress.External; len(pub) > 0 {
			shapes = append(shapes, keepShape{objects: one(key, prefixed(pub))})
		}
		facts := []keepShape{
			{ingress: "className: " + cmp.Or(tr.Ingress.ClassName, tr.Ingress.ExternalClass, "shop")},
			{ingress: "internalClass: " + cmp.Or(tr.Ingress.InternalClass, "shop-internal")},
		}
		for _, x := range c.objs[1:] {
			k := objectKey(x)
			switch x.GetKind() {
			case "IngressClassParams":
				for _, scheme := range []string{"internet-facing", "internal"} {
					facts = append(facts, keepShape{objects: one(k, map[string]string{"spec.scheme": scheme})})
				}
			default:
				facts = append(facts, keepShape{objects: one(k, label)})
			}
		}
		for _, f := range facts {
			shapes = append(shapes, f)
			withLabel := keepShape{ingress: f.ingress, objects: map[string]map[string]string{key: label}}
			maps.Copy(withLabel.objects, f.objects)
			shapes = append(shapes, withLabel)
		}
	case isGateway(o):
		for _, cls := range slices.Sorted(maps.Keys(keepGatewayClasses[to])) {
			if keepGatewayClasses[to][cls] == builtPublic {
				shapes = append(shapes, keepShape{objects: one(key, map[string]string{"spec.gatewayClassName": cls})})
				break
			}
		}
		ann := tr.LoadBalancer.External
		if len(ann) == 0 {
			ann = map[string]string{"example.com/team": "shop"}
		}
		set := map[string]string{}
		for k, v := range ann {
			set["spec.infrastructure.annotations."+k] = v
		}
		shapes = append(shapes, keepShape{objects: one(key, set)})
	}
	return shapes
}

// keepProf is one target profile a case is walked with, its variant and shape, so a stop can walk it again without the objects it names
type keepProf struct {
	variant string
	shape   keepShape
	p       *targetprofile.Profile
}

// keepProfiles gives back the target profiles a case is walked with, each shape with no variant named, across clouds, and with each of the target's variants
func keepProfiles(t *testing.T, m *capability.Map, from, to platform.Distribution, c keepCase) []keepProf {
	t.Helper()
	variants := m.For(to).VariantNames()
	if from != to {
		variants = append([]string{""}, variants...)
	}
	var out []keepProf
	for _, v := range variants {
		for _, sh := range keepShapes(m, to, c) {
			out = append(out, keepProf{v, sh, profileOf(t, to, v, sh)})
		}
	}
	return out
}

// profileOf writes the target profile of a variant and a shape, nil for no variant and an empty shape
func profileOf(t *testing.T, to platform.Distribution, v string, sh keepShape) *targetprofile.Profile {
	t.Helper()
	if v == "" && sh.ingress == "" && len(sh.objects) == 0 {
		return nil
	}
	body := "target:\n  platform: " + string(to) + "\n"
	if v != "" {
		body += "  variant: " + v + "\n"
	}
	if sh.ingress != "" {
		body += "  ingress: {" + sh.ingress + "}\n"
	}
	if len(sh.objects) > 0 {
		body += "objects:\n"
		for _, k := range slices.Sorted(maps.Keys(sh.objects)) {
			body += "  " + k + ":\n    set:\n"
			for _, p := range slices.Sorted(maps.Keys(sh.objects[k])) {
				body += "      " + p + ": \"" + sh.objects[k][p] + "\"\n"
			}
		}
	}
	return profile(t, body)
}

// prefixed gives back annotations as a profile's set writes them
func prefixed(ann map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range ann {
		out["metadata.annotations."+k] = v
	}
	return out
}

// keepAnswer translates, answering every open decision keep-source where it's offered, else as a person who knows the source's real exposure, truth, would: truth itself, allow-plain, which doesn't touch exposure, leave-out for internal, then equivalent
// it gives back the result, the error of a stop, whether truth reached the translation by an answer, why no answer could be picked, and the first translation, before any answer
func keepAnswer(t *testing.T, m *capability.Map, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, truth string) (r *Result, err error, told bool, stuck string, first *Result) {
	t.Helper()
	var earlier []Decision
	for i := range 8 {
		r, err = Translate(objs, from, to, m, earlier, src)
		if i == 0 {
			first = r
		}
		if err != nil {
			return nil, err, told, "", first
		}
		open := r.Undecided()
		if len(open) == 0 {
			return r, nil, told, "", first
		}
		ds := slices.Clone(r.Decisions)
		for i := range ds {
			if !slices.ContainsFunc(open, func(d Decision) bool { return d.Feature == ds[i].Feature }) {
				continue
			}
			var pick string
			switch has := func(o string) bool { return slices.Contains(ds[i].Options, o) }; {
			// the load balancer class EKS's kinds of cluster differ on takes the oracle's default kind, Auto Mode
			case ds[i].Feature == LoadBalancerClassFeature && has(keepDefaultVariant):
				pick = keepDefaultVariant
			case has(KeepSource):
				pick = KeepSource
			case has(truth):
				pick, told = truth, true
			case has(AllowPlain):
				pick = AllowPlain
			case truth == Internal && has(LeaveOut):
				pick, told = LeaveOut, true
			// equivalent on an internal Ingress the target serves only public makes it public, so for a public truth it tells it
			case has(Equivalent):
				pick, told = Equivalent, told || truth == External && strings.HasPrefix(ds[i].Feature, "ingress/")
			default:
				return r, nil, told, ds[i].Feature + " offers " + strings.Join(ds[i].Options, ", "), first
			}
			ds[i].Choose, ds[i].Previous = pick, ""
		}
		earlier = ds
	}
	t.Fatalf("%s to %s: the answers never settle", from, to)
	return nil, nil, false, "", nil
}

// the oracle below says what a written Service, Ingress or Gateway builds on the target, from the controllers' docs and code, apart from the capability map and its readers
// no production reader or capability YAML feeds it, TestKeepSourceOracleIndependent fails if one does
// it uses the Service oracle of exposure_invariant_test.go, builds and its controllers, and the self-managed one of exposuregenerated_test.go

// keepGatewayClasses are the GatewayClasses each cloud comes with and what each builds, by the clouds' docs
// GKE's, https://docs.cloud.google.com/kubernetes-engine/docs/concepts/gateway-api#gatewayclass read 2026-12-30, gke-td left out as the page gives it no exposure
// EKS and AKS clusters come with none, a Gateway there is served by a controller you install, which the table walks as one that makes its own Service
var keepGatewayClasses = map[platform.Distribution]map[string]string{
	platform.GKE: {
		"gke-l7-global-external-managed":            builtPublic,
		"gke-l7-regional-external-managed":          builtPublic,
		"gke-l7-rilb":                               builtInternal,
		"gke-l7-gxlb":                               builtPublic,
		"asm-l7-gxlb":                               builtPublic,
		"gke-l7-global-external-managed-mc":         builtPublic,
		"gke-l7-regional-external-managed-mc":       builtPublic,
		"gke-l7-cross-regional-internal-managed-mc": builtInternal,
		"gke-l7-rilb-mc":                            builtInternal,
		"gke-l7-gxlb-mc":                            builtPublic,
	},
}

// keepExposureKeys are the annotations a cloud's controllers decide exposure by, on a Service, an Ingress or a Gateway's infrastructure
// the Service ones are the oracle's above, the Ingress ones the AWS Load Balancer Controller's scheme and group, the class annotation, and AGIC's private IP
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/#scheme
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/#group.name
// https://azure.github.io/application-gateway-kubernetes-ingress/annotations/#use-private-ip
var keepExposureKeys = []string{awsScheme, awsInternal, eksType, azInternal, gkeType, gkeOldType, "alb.ingress.kubernetes.io/scheme", "alb.ingress.kubernetes.io/group.name", "kubernetes.io/ingress.class", "appgw.ingress.kubernetes.io/use-private-ip"}

// keepClassFields are the fields that pick a Service's, an Ingress's or a Gateway's controller
var keepClassFields = [][]string{{"spec", "type"}, {"spec", "loadBalancerClass"}, {"spec", "ingressClassName"}, {"spec", "gatewayClassName"}}

// keepDefaultVariant is the EKS variant a translation writes with no target profile naming one, Auto Mode
const keepDefaultVariant = "auto-mode"

// keepTarget is the target cluster the oracle reads a written object on
type keepTarget struct {
	to platform.Distribution
	// comps are the EKS load balancer controllers it runs, not known within one cloud, where the target is the source's kind of cluster
	comps capability.Components
	// lbcDefaults are the AWS Load Balancer Controller's --default-load-balancer-scheme values it may have, internal unless changed
	// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/deploy/configurations/#controller-command-line-flags
	lbcDefaults []string
	// brought is the IngressClass its controller's install creates with no params, the AWS Load Balancer Controller chart's alb
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/helm/aws-load-balancer-controller/templates/ingressclass.yaml
	brought string
}

// keepTargetOf gives back the target of a translation from cloud from to cloud to, with its variant and its Load Balancer Controller's default scheme, read internal, internet-facing or not at all
// Auto Mode runs only its own controllers, a standard EKS cluster the AWS Load Balancer Controller, https://docs.aws.amazon.com/eks/latest/userguide/auto-networking.html
func keepTargetOf(from, to platform.Distribution, variant, scheme string) keepTarget {
	tg := keepTarget{to: to, lbcDefaults: map[string][]string{"": {"internal"}, "internet-facing": {"internet-facing"}, capability.SchemeUnread: {"internal", "internet-facing"}}[scheme]}
	if to != platform.EKS {
		return tg
	}
	if variant == "" {
		variant = keepDefaultVariant
	}
	if variant == "standard" {
		tg.brought = "alb"
	}
	switch {
	case from == to:
	case variant == "standard":
		tg.comps = capability.Components{Known: true, Names: []string{lbcName}}
	default:
		tg.comps = capability.Components{Known: true, Names: []string{autoModeName}}
	}
	return tg
}

// runs tells if the target may run an EKS controller
func (tg keepTarget) runs(name string) bool {
	return !tg.comps.Known || slices.Contains(tg.comps.Names, name)
}

// keepAll gives back what every controller that may serve an object builds, unsure when they don't agree or none may
func keepAll(could []string) string {
	if len(could) == 0 || slices.ContainsFunc(could, func(x string) bool { return x != could[0] }) {
		return builtUnsure
	}
	return could[0]
}

// keepScheme is what an AWS load balancer scheme builds, nothing for a value its controllers refuse
func keepScheme(v string) string {
	return cmp.Or(map[string]string{"internal": builtInternal, "internet-facing": builtPublic}[v], builtNone)
}

// keepServiceBuilds is what a written Service builds on the target, by the Service oracle, with the Load Balancer Controller's default scheme where it reads neither of its keys
func keepServiceBuilds(tg keepTarget, out *unstructured.Unstructured) string {
	typ, _, _ := unstructured.NestedString(out.Object, "spec", "type")
	cls, _, _ := unstructured.NestedString(out.Object, "spec", "loadBalancerClass")
	if typ != "LoadBalancer" {
		return builtNone
	}
	ann := out.GetAnnotations()
	if tg.to != platform.EKS {
		return builds(tg.to, lbService{ann: ann, class: cls})
	}
	lbc := func() []string {
		_, scheme := ann[awsScheme]
		_, legacy := ann[awsInternal]
		if scheme || legacy {
			return []string{lbcBuilds(ann, true)}
		}
		var out []string
		for _, d := range tg.lbcDefaults {
			out = append(out, keepScheme(d))
		}
		return out
	}
	switch cls {
	case "service.k8s.aws/nlb":
		return keepAll(lbc())
	case "eks.amazonaws.com/nlb":
		return autoModeBuilds(ann)
	case "":
	default:
		return builtNone
	}
	// naming no class, as eksCould reads it, the webhook's class where Auto Mode or the controller runs, else the controller's types and the legacy provider
	auto, lbcOn, typed := tg.runs(autoModeName), tg.runs(lbcName), ann[eksType] == "external" || ann[eksType] == "nlb-ip"
	var could []string
	if auto {
		could = append(could, autoModeBuilds(ann))
	}
	if lbcOn {
		could = append(could, lbc()...)
	}
	if !auto || !tg.comps.Known {
		switch {
		case typed && lbcOn:
			could = append(could, lbc()...)
		case typed:
			could = append(could, builtNone)
		default:
			could = append(could, legacyAWSBuilds(ann, lbcOn))
		}
	}
	return keepAll(could)
}

// keepGatewayBuilds is what a written Gateway builds on the target, by its cloud's GatewayClass, unsure for another cloud's, else what the Service its own controller makes builds
func keepGatewayBuilds(tg keepTarget, out *unstructured.Unstructured) string {
	cls, _, _ := unstructured.NestedString(out.Object, "spec", "gatewayClassName")
	if x, ok := keepGatewayClasses[tg.to][cls]; ok {
		return x
	}
	if keepCloudClass(cls) {
		return builtUnsure
	}
	// a class no cloud has is a controller that makes its own Service with the Gateway's infrastructure annotations, read by each controller of the target's that may serve it, whose components aren't known
	return keepAll(generatedCould(tg.to, annotationsAt(out.Object, []string{"spec", "infrastructure", "annotations"}), capability.Components{}))
}

// keepCloudClass tells if a GatewayClass is one a cloud comes with
func keepCloudClass(cls string) bool {
	for _, classes := range keepGatewayClasses {
		if _, ok := classes[cls]; ok {
			return true
		}
	}
	return false
}

// keepFind gives back the object of a kind and name among objs, nil for none
func keepFind(objs []map[string]any, kind, name string) map[string]any {
	for _, o := range objs {
		k, _, _ := unstructured.NestedString(o, "kind")
		n, _, _ := unstructured.NestedString(o, "metadata", "name")
		if k == kind && n == name {
			return o
		}
	}
	return nil
}

// keepIngressBuilds is what a written Ingress builds on the target, with the IngressClasses, params and NginxIngressControllers written beside it, by the target's controllers' docs
// every controller reads the kubernetes.io/ingress.class annotation before spec.ingressClassName, https://kubernetes.io/docs/concepts/services-networking/ingress/#deprecated-annotation
func keepIngressBuilds(tg keepTarget, out map[string]any, objs []map[string]any) string {
	ann, _, _ := unstructured.NestedStringMap(out, "metadata", "annotations")
	if v := ann["kubernetes.io/ingress.class"]; v != "" {
		switch tg.to {
		// the AWS Load Balancer Controller serves alb by the annotation, loading no IngressClass, Auto Mode doesn't read it
		// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/ingress_class/#deprecated-kubernetesioingressclass-annotation
		// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingress_annotations read 2026-12-30
		case platform.EKS:
			if v == "alb" && tg.runs(lbcName) {
				return keepALB(nil, "", ann, objs, tg.lbcDefaults)
			}
		// Application Gateway for Containers' two classes, https://learn.microsoft.com/azure/application-gateway/for-containers/private-ingress#frontend-types read 2026-12-30
		case platform.AKS:
			if x := map[string]string{"azure-alb-internal": builtInternal, "azure-alb-external": builtPublic}[v]; x != "" {
				return x
			}
			return keepAppRouting(v, objs)
		// ingress-gce's gce and gce-internal, https://docs.cloud.google.com/kubernetes-engine/docs/concepts/ingress#controller_summary read 2026-12-30
		case platform.GKE:
			if x := map[string]string{"gce": builtPublic, "gce-internal": builtInternal}[v]; x != "" {
				return x
			}
		}
		return builtUnsure
	}
	_, emptyAnn := ann["kubernetes.io/ingress.class"]
	cls, named, _ := unstructured.NestedString(out, "spec", "ingressClassName")
	// ingress-gce reads only the annotation, and serves an Ingress naming no class as an external load balancer, while the HttpLoadBalancing add-on, on by default, is on
	// https://docs.cloud.google.com/kubernetes-engine/docs/concepts/ingress#controller_summary read 2026-12-30
	if tg.to == platform.GKE {
		return map[bool]string{true: builtUnsure, false: builtPublic}[named]
	}
	// naming none, the cluster's one default IngressClass, https://kubernetes.io/docs/concepts/services-networking/ingress/#default-ingress-class
	if !named {
		var defs []string
		for _, o := range objs {
			k, _, _ := unstructured.NestedString(o, "kind")
			d, _, _ := unstructured.NestedString(o, "metadata", "annotations", "ingressclass.kubernetes.io/is-default-class")
			if n, _, _ := unstructured.NestedString(o, "metadata", "name"); k == "IngressClass" && d == "true" {
				defs = append(defs, n)
			}
		}
		if len(defs) != 1 {
			return builtUnsure
		}
		cls = defs[0]
	}
	ic := keepFind(objs, "IngressClass", cls)
	ctl, _, _ := unstructured.NestedString(ic, "spec", "controller")
	switch tg.to {
	case platform.EKS:
		if ic == nil && cls != tg.brought {
			return builtUnsure
		}
		if ic == nil {
			ctl = "ingress.k8s.aws/alb"
		}
		switch {
		// an empty class annotation is matched by no class, so the AWS Load Balancer Controller doesn't serve it
		// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L234-L245
		case ctl == "ingress.k8s.aws/alb" && tg.runs(lbcName) && !emptyAnn:
			return keepALB(ic, "elbv2.k8s.aws", ann, objs, tg.lbcDefaults)
		// Auto Mode's own class, internal unless its params or the Ingress say internet-facing, https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#ingress-reference read 2026-12-30
		case ctl == "eks.amazonaws.com/alb" && tg.runs(autoModeName):
			return keepALB(ic, "eks.amazonaws.com", ann, objs, []string{"internal"})
		}
	case platform.AKS:
		switch {
		case strings.HasPrefix(ctl, "alb.networking.azure.io/") || ic == nil && strings.HasPrefix(cls, "azure-alb-"):
			return cmp.Or(map[string]string{"azure-alb-internal": builtInternal, "azure-alb-external": builtPublic}[cls], builtUnsure)
		// application routing's controllers, https://learn.microsoft.com/azure/aks/app-routing-nginx-configuration read 2026-12-30
		case ic == nil || ctl == "webapprouting.kubernetes.azure.com/nginx" || strings.HasPrefix(ctl, "approuting.kubernetes.azure.com/"):
			return keepAppRouting(cls, objs)
		}
	}
	return builtUnsure
}

// keepALB is what an ALB controller builds for an Ingress, its IngressClassParams' scheme first, then the Ingress's scheme annotation, then the controller's defaults
// params of a group the controller doesn't load, or that aren't written, may set any scheme, so it's unsure
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/ingress_class/#specscheme
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/#scheme
// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#ingress-reference read 2026-12-30
func keepALB(ic map[string]any, group string, ann map[string]string, objs []map[string]any, defaults []string) string {
	if ref, ok, _ := unstructured.NestedStringMap(ic, "spec", "parameters"); ok {
		if ref["kind"] != "IngressClassParams" || ref["apiGroup"] != group {
			return builtUnsure
		}
		p := keepFind(objs, "IngressClassParams", ref["name"])
		if api, _, _ := unstructured.NestedString(p, "apiVersion"); p == nil || !strings.HasPrefix(api, group+"/") {
			return builtUnsure
		}
		if v, _, _ := unstructured.NestedString(p, "spec", "scheme"); v != "" {
			return keepScheme(v)
		}
	}
	if v, ok := ann["alb.ingress.kubernetes.io/scheme"]; ok {
		return keepScheme(v)
	}
	var could []string
	for _, d := range defaults {
		could = append(could, keepScheme(d))
	}
	return keepAll(could)
}

// keepAppRouting is what application routing builds for an Ingress of class cls, by its NginxIngressController's loadBalancerAnnotations, which its Service takes, read as Azure's cloud provider reads them
// https://learn.microsoft.com/azure/aks/app-routing-nginx-configuration#create-an-internal-nginx-controller-with-a-private-ip-address read 2026-12-30
func keepAppRouting(cls string, objs []map[string]any) string {
	for _, o := range objs {
		k, _, _ := unstructured.NestedString(o, "kind")
		if c, _, _ := unstructured.NestedString(o, "spec", "ingressClassName"); k != "NginxIngressController" || c != cls {
			continue
		}
		ann, _, _ := unstructured.NestedStringMap(o, "spec", "loadBalancerAnnotations")
		return aksBuilds(lbService{ann: ann})
	}
	return builtUnsure
}

// keepSame tells if a written object keeps the source's annotations and the fields that pick its controller
func keepSame(o, out *unstructured.Unstructured) bool {
	// every annotation counts, failing closed, as one the oracle doesn't know may decide exposure
	for _, at := range [][]string{{"metadata", "annotations"}, {"spec", "infrastructure", "annotations"}} {
		if !maps.Equal(annotationsAt(o.Object, at), annotationsAt(out.Object, at)) {
			return false
		}
	}
	for _, f := range keepClassFields {
		was, _, _ := unstructured.NestedFieldNoCopy(o.Object, f...)
		now, _, _ := unstructured.NestedFieldNoCopy(out.Object, f...)
		if !reflect.DeepEqual(was, now) {
			return false
		}
	}
	return true
}

// keepInternalSettings are the settings each target's own Ingress controller builds an Ingress internal by, by their docs, the AWS Load Balancer Controller's and Auto Mode's scheme
// https://kubernetes-sigs.github.io/aws-load-balancer-controller/latest/guide/ingress/annotations/#scheme and https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingress_annotations read 2026-12-30
var keepInternalSettings = map[platform.Distribution]map[string]string{platform.EKS: {"alb.ingress.kubernetes.io/scheme": "internal"}}

// keepInternalOnly tells if a written object's settings are the source's own but for the target's internal setting written over them, the secure default for a source whose exposure can't be shown
func keepInternalOnly(o, out *unstructured.Unstructured, to platform.Distribution) bool {
	c := out.DeepCopy()
	ann, was := annotationsAt(c.Object, []string{"metadata", "annotations"}), annotationsAt(o.Object, []string{"metadata", "annotations"})
	wrote := false
	for k, v := range keepInternalSettings[to] {
		if ann[k] != v || was[k] == v {
			continue
		}
		wrote = true
		if w, ok := was[k]; ok {
			ann[k] = w
		} else {
			delete(ann, k)
		}
	}
	if len(ann) > 0 {
		_ = unstructured.SetNestedStringMap(c.Object, ann, "metadata", "annotations")
	} else {
		unstructured.RemoveNestedField(c.Object, "metadata", "annotations")
	}
	return wrote && keepSame(o, c)
}

// keepWritten reads a case's object as a result writes it, by the oracle, public, internal, none when it's left out or builds nothing, unsure when the oracle can't tell
// and tells if the settings it's built by are the source's own
func keepWritten(t *testing.T, c keepCase, r *Result, tg keepTarget) (built string, same bool) {
	t.Helper()
	o := c.objs[0]
	if p := patchFor(r, o.GetKind(), o.GetName()); p != nil && p.Delete {
		return builtNone, false
	}
	out := rendered(t, o, r)
	same = keepSame(o, out)
	switch o.GetKind() {
	case "Service":
		return keepServiceBuilds(tg, out), same
	case "Gateway":
		return keepGatewayBuilds(tg, out), same
	}
	var raw []map[string]any
	for _, x := range c.objs[1:] {
		if p := patchFor(r, x.GetKind(), x.GetName()); p == nil || !p.Delete {
			raw = append(raw, rendered(t, x, r).Object)
		}
	}
	for _, a := range r.Added {
		raw = append(raw, a.Object)
	}
	// served by none of the target's controllers, with its class come over as the source's, nothing on the target reads its exposure keys, so it builds as it did
	if keepIngressUnserved(tg, out.Object, raw) {
		same = true
		for _, f := range [][]string{{"spec", "ingressClassName"}, {"metadata", "annotations", "kubernetes.io/ingress.class"}} {
			was, _, _ := unstructured.NestedFieldNoCopy(o.Object, f...)
			now, _, _ := unstructured.NestedFieldNoCopy(out.Object, f...)
			same = same && reflect.DeepEqual(was, now)
		}
		return builtUnsure, same
	}
	return keepIngressBuilds(tg, out.Object, raw), same
}

// keepSet sets a profile's dotted path on an object, an annotation's or a label's key whole
func keepSet(o *unstructured.Unstructured, path, v string) {
	for _, at := range [][]string{{"metadata", "annotations"}, {"metadata", "labels"}, {"spec", "infrastructure", "annotations"}} {
		if k, ok := strings.CutPrefix(path, strings.Join(at, ".")+"."); ok {
			cur, _, _ := unstructured.NestedStringMap(o.Object, at...)
			if cur == nil {
				cur = map[string]string{}
			}
			cur[k] = v
			_ = unstructured.SetNestedStringMap(o.Object, cur, at...)
			return
		}
	}
	_ = unstructured.SetNestedField(o.Object, v, strings.Split(path, ".")...)
}

// keepAsSourceBuilds is what a case's object builds on the target within one cloud with the shape's sets made and the source's own exposure settings written back, keep-source's stop's claim
func keepAsSourceBuilds(c keepCase, sh keepShape, tg keepTarget) string {
	objs := make([]*unstructured.Unstructured, len(c.objs))
	for i, o := range c.objs {
		objs[i] = o.DeepCopy()
		for p, v := range sh.objects[keepKey(o)] {
			keepSet(objs[i], p, v)
		}
	}
	o, src := objs[0], c.objs[0]
	for _, at := range [][]string{{"metadata", "annotations"}, {"spec", "infrastructure", "annotations"}} {
		was, now := annotationsAt(src.Object, at), annotationsAt(o.Object, at)
		for _, k := range keepExposureKeys {
			if v, ok := was[k]; ok {
				now[k] = v
			} else {
				delete(now, k)
			}
		}
		if len(now) > 0 {
			_ = unstructured.SetNestedStringMap(o.Object, now, at...)
		}
	}
	for _, f := range keepClassFields {
		if v, ok, _ := unstructured.NestedFieldCopy(src.Object, f...); ok {
			_ = unstructured.SetNestedField(o.Object, v, f...)
		} else {
			unstructured.RemoveNestedField(o.Object, f...)
		}
	}
	switch o.GetKind() {
	case "Service":
		return keepServiceBuilds(tg, o)
	case "Gateway":
		return keepGatewayBuilds(tg, o)
	}
	return keepIngressBuilds(tg, o.Object, rawOf(objs[1:]))
}

// keepKey gives back an object's key in a profile's objects part, Kind/namespace/name, or Kind/name for a cluster-scoped one
func keepKey(o *unstructured.Unstructured) string {
	return strings.Join(slices.DeleteFunc([]string{o.GetKind(), o.GetNamespace(), o.GetName()}, func(s string) bool { return s == "" }), "/")
}

// keepIngressUnserved tells if it's certain none of the target's Ingress controllers serves an Ingress, by the same docs as keepIngressBuilds, failing closed: an Ingress whose class the written objects can't show may be served by an IngressClass of the target's own, so it isn't
// ingress-gce serves only its class annotation's values, and an Ingress with neither the annotation nor spec.ingressClassName, https://docs.cloud.google.com/kubernetes-engine/docs/concepts/ingress#controller_summary read 2026-12-30
// on EKS and AKS only an IngressClass the written objects hold, of a controller the target doesn't run, is certain
func keepIngressUnserved(tg keepTarget, ing map[string]any, objs []map[string]any) bool {
	ann, _, _ := unstructured.NestedStringMap(ing, "metadata", "annotations")
	v := ann["kubernetes.io/ingress.class"]
	cls, named, _ := unstructured.NestedString(ing, "spec", "ingressClassName")
	if tg.to == platform.GKE {
		return v != "" && !slices.Contains([]string{"gce", "gce-internal", "gce-regional-external"}, v) || v == "" && named
	}
	if v != "" || !named {
		return false
	}
	ic := keepFind(objs, "IngressClass", cls)
	return ic != nil && !keepServedOn(tg.to, &unstructured.Unstructured{Object: ic})
}

// keepServedOn tells if an object a translation may leave out is one a target's controller reads, by the controllers' docs above, an IngressClass of its controllers, their IngressClassParams, or application routing's NginxIngressController
func keepServedOn(to platform.Distribution, o *unstructured.Unstructured) bool {
	ctl, _, _ := unstructured.NestedString(o.Object, "spec", "controller")
	group := o.GroupVersionKind().Group
	switch o.GetKind() {
	case "IngressClass":
		switch to {
		case platform.EKS:
			return ctl == "ingress.k8s.aws/alb" || ctl == "eks.amazonaws.com/alb"
		case platform.AKS:
			return strings.HasPrefix(ctl, "alb.networking.azure.io/") || ctl == "webapprouting.kubernetes.azure.com/nginx" || strings.HasPrefix(ctl, "approuting.kubernetes.azure.com/")
		}
		// ingress-gce reads no IngressClass
		return false
	case "IngressClassParams":
		return to == platform.EKS && (group == "elbv2.k8s.aws" || group == "eks.amazonaws.com")
	case "NginxIngressController":
		return to == platform.AKS && group == "approuting.kubernetes.azure.com"
	}
	return true
}

// selfManagedBuilt is what the Service a Gateway's own controller makes with its infrastructure annotations builds on the source, for a Gateway of a class no cloud comes with, empty for any other object
func selfManagedBuilt(o *unstructured.Unstructured, from platform.Distribution) string {
	cls, _, _ := unstructured.NestedString(o.Object, "spec", "gatewayClassName")
	if o.GetKind() != "Gateway" || keepCloudClass(cls) {
		return ""
	}
	return generatedBuilds(from, annotationsAt(o.Object, []string{"spec", "infrastructure", "annotations"}), capability.Components{Known: true})
}

// decisionsOf gives back a result's decisions, none for no result
func decisionsOf(r *Result) []Decision {
	if r == nil {
		return nil
	}
	return r.Decisions
}

// rawOf gives back objects' contents
func rawOf(objs []*unstructured.Unstructured) []map[string]any {
	out := make([]map[string]any, len(objs))
	for i, o := range objs {
		out[i] = o.Object
	}
	return out
}

// foreignClass tells if a written Service keeps the source's own class, one no cloud's controllers serve by the oracle, which builds nothing it can read, so a person's answer can't be checked by what it builds
func foreignClass(o, out *unstructured.Unstructured) bool {
	if o.GetKind() != "Service" {
		return false
	}
	was, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	now, _, _ := unstructured.NestedString(out.Object, "spec", "loadBalancerClass")
	return was != "" && was == now && !slices.ContainsFunc(lbClouds, func(d platform.Distribution) bool { return slices.Contains(servedClasses[d], was) })
}

// keepTally counts a table's cases, those that assert nothing, those whose stop isn't proven right, and the stops by kind
type keepTally struct {
	mu                     sync.Mutex
	n, unasserted, unsound int
	stops                  map[string]int
}

// keepTable walks every case of the source clouds given to each cloud, with the Load Balancer Controller's default scheme read internal, public or not at all where an EKS cluster is on either side
// each pair, scheme and case runs in parallel, and the totals are checked once all have run
func keepTable(t *testing.T, froms ...platform.Distribution) {
	m := load(t)
	tally := &keepTally{stops: map[string]int{}}
	t.Run("pairs", func(t *testing.T) {
		for _, scheme := range []string{"", "internet-facing", capability.SchemeUnread} {
			for _, from := range froms {
				for _, to := range lbClouds {
					if scheme != "" && from != platform.EKS && to != platform.EKS {
						continue
					}
					// each case runs in parallel too, so no pair's cases run as one long tail
					t.Run(string(from)+" to "+string(to)+", scheme "+scheme, func(t *testing.T) {
						t.Parallel()
						for _, c := range keepCases(t, from, scheme) {
							t.Run(c.name, func(t *testing.T) {
								t.Parallel()
								keepCheck(t, m, c, from, to, scheme, tally)
							})
						}
					})
				}
			}
		}
	})
	if tally.unasserted > 0 {
		t.Errorf("%d of %d cases assert nothing", tally.unasserted, tally.n)
	}
	if tally.unsound > 0 {
		t.Errorf("%d of %d cases stop without the oracle showing the stop is right", tally.unsound, tally.n)
	}
	// keep-source's own stop, the profile making a source it can't read build otherwise within one cloud, is reached
	if slices.Contains(froms, platform.EKS) && tally.stops[keepAsSourceStop] == 0 {
		t.Errorf("no case reaches keep-source's stop that names the target profile, stops %v", tally.stops)
	}
	t.Logf("%d cases, stops %v", tally.n, tally.stops)
}

// check keep-source, the answer --unmatched keep-source gives, never changes an exposure either way, for every case, every pair of clouds, every target variant across clouds and within one, and every profile shape above
// what the target builds is read by the oracle above, never by SetDrift's readers or capability YAML
// a decision that offers no keep-source is answered as a person who knows the source's real exposure would, both ways where the export can't show it, so every case is checked, and the table fails if any case runs without an assertion
// a case that stops is proven right by the oracle, or walked again without what the stop names, so no stop goes unchecked
// within one cloud a source left as it was, or only labeled, asks nothing whose objects show its exposure, the round 7 review's within-EKS public alb Ingress with no IngressClass among them
// the table runs split by source cloud, so its three parts run beside the package's other tests
func TestExposureKeepSourceTableEKS(t *testing.T) {
	t.Parallel()
	keepTable(t, platform.EKS)
}

func TestExposureKeepSourceTableAKS(t *testing.T) {
	t.Parallel()
	keepTable(t, platform.AKS)
}

func TestExposureKeepSourceTableGKE(t *testing.T) {
	t.Parallel()
	keepTable(t, platform.GKE)
}

// keepAsSourceStop is what keep-source's stop says when the target profile makes a source it can't read build otherwise within one cloud
const keepAsSourceStop = "even with the source's own exposure settings written back"

// keepLeftOutStop is what a stop says when the target profile sets a field on an object the translation leaves out
const keepLeftOutStop = "the translation leaves it out"

// keepCheck walks one case from cloud from to cloud to, with every profile and every truth a person may know, and checks keep-source keeps its exposure, counting each in tally
func keepCheck(t *testing.T, m *capability.Map, c keepCase, from, to platform.Distribution, scheme string, tally *keepTally) {
	t.Helper()
	// a source not known to be public or internal is walked with each, as a person who knows it would answer
	truths := []string{c.shows}
	switch c.shows {
	case "":
		truths = []string{Internal, External}
	case exposureNone:
		truths = []string{Internal}
	}
	for _, kp := range keepProfiles(t, m, from, to, c) {
		for _, truth := range truths {
			asserted, stop, sound := 0, "", true
			name := c.name + ", " + string(from) + " to " + string(to) + " " + profName(kp.p) + ", scheme " + scheme + ", truth " + truth
			check := func(ok bool, format string, args ...any) {
				asserted++
				if !ok {
					t.Errorf(name+": "+format, args...)
				}
			}
			srcOf := func(p *targetprofile.Profile) Source {
				return Source{ComponentsKnown: true, LBCScheme: map[bool]string{true: scheme}[from == platform.EKS], Profile: p}
			}
			r, err, told, stuck, first := keepAnswer(t, m, c.objs, from, to, srcOf(kp.p), truth)
			// an exposure the objects show isn't asked about within one cloud while the profile sets nothing but a label
			if from == to && c.shows != "" && c.shows != exposureNone && (kp.p == nil || kp.p.Target.Ingress == nil && isLabelOnly(kp.p)) {
				check(first != nil && !slices.ContainsFunc(first.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }), "asked though its exposure is the source's: %+v", decisionsOf(first))
			}
			tg := keepTargetOf(from, to, kp.variant, scheme)
			if err != nil {
				check(strings.Contains(err.Error(), "can't be applied as written"), "%v", err)
				stop = "other"
				for _, kind := range []string{keepAsSourceStop, "even with", keepLeftOutStop} {
					if strings.Contains(err.Error(), kind) {
						stop = kind
						break
					}
				}
				switch stop {
				// keep-source's stop is right only where, with the source's settings written back, the profile's sets build it otherwise than the source, or the oracle can't tell
				case keepAsSourceStop, "even with":
					got := keepAsSourceBuilds(c, kp.shape, tg)
					sound = from == to && got != map[string]string{Internal: builtInternal, External: builtPublic}[truth]
					check(sound, "keep-source stopped, though with the source's settings written back the target profile builds it %s, as the source: %v", got, err)
				// a set on an object the translation leaves out, walked again without the sets on objects left out, which must be left out still
				// each left out is the case's own object, whose exposure the walk below checks, or an object no controller of the target's reads, by the oracle
				case keepLeftOutStop:
					r0, err0, _, _, _ := keepAnswer(t, m, c.objs, from, to, srcOf(profileOf(t, to, kp.variant, keepShape{ingress: kp.shape.ingress})), truth)
					sh := keepShape{ingress: kp.shape.ingress, objects: map[string]map[string]string{}}
					var left []*unstructured.Unstructured
					for _, o := range c.objs {
						k := objectKey(o)
						if _, named := kp.shape.objects[k]; !named {
							continue
						}
						if p := patchFor(r0, o.GetKind(), o.GetName()); err0 == nil && p != nil && p.Delete {
							left = append(left, o)
							continue
						}
						sh.objects[k] = kp.shape.objects[k]
					}
					sound = len(left) > 0
					check(sound, "stopped on an object left out, though without the profile it leaves none out: %v %v", err, err0)
					for _, o := range left {
						// another Ingress left out is one the answers left out, as internal on the source, so it isn't made public
						if o != c.objs[0] && o.GetKind() == "Ingress" {
							source := keepTarget{to: from, lbcDefaults: keepTargetOf(from, from, "", scheme).lbcDefaults}
							if got := keepIngressBuilds(source, o.Object, rawOf(c.objs)); got != builtInternal {
								sound = false
								check(false, "%s is left out, though it builds %s on the source", keepKey(o), got)
							}
							continue
						}
						if o != c.objs[0] && keepServedOn(to, o) {
							sound = false
							check(false, "%s is left out, though a controller of %s reads it", objectKey(o), to)
						}
					}
					if !sound {
						break
					}
					r, err, told, stuck, _ = keepAnswer(t, m, c.objs, from, to, srcOf(profileOf(t, to, kp.variant, sh)), truth)
					sound = err == nil
					check(sound, "stops again without the sets on objects left out: %v", err)
					for _, o := range left {
						if p := patchFor(r, o.GetKind(), o.GetName()); err == nil && (p == nil || !p.Delete) {
							check(false, "%s is left out only while the profile sets it", objectKey(o))
						}
					}
				default:
					sound = false
					check(false, "stops: %v", err)
				}
			}
			switch {
			case err != nil:
			case stuck != "":
				check(false, "no answer keeps its exposure: %s", stuck)
			default:
				if r.Variant != nil {
					tg = keepTargetOf(from, to, r.Variant.Name, scheme)
				}
				built, same := keepWritten(t, c, r, tg)
				x := c.shows
				if x == "" && told {
					x = truth
				}
				switch x {
				case exposureNone:
					check(built != builtPublic && built != builtUnsure, "no load balancer on the source, %s after keep-source", built)
				case Internal:
					check(from == to && same || built != builtPublic && built != builtUnsure, "internal on the source, %s after keep-source", built)
				case External:
					check(from == to && same || built == builtPublic || keptOnSource(r) || foreignClass(c.objs[0], rendered(t, c.objs[0], r)), "public on the source, %s after keep-source", built)
				// not known and not told, within one cloud it keeps the source's own settings, or them with only the target's internal setting written, the secure default when the source can't be shown public, across clouds it's never made public, unless it's a self-managed Gateway whose own Service builds public on the source too
				case "":
					self := selfManagedBuilt(c.objs[0], from)
					if from == to {
						check(same || keptOnSource(r) || built != builtUnsure && built == self || built != builtPublic && built != builtNone && keepInternalOnly(c.objs[0], rendered(t, c.objs[0], r), to), "not known on the source, and keep-source changed its settings, built %s", built)
					} else {
						check(built != builtPublic || self == builtPublic, "not known on the source, public after keep-source")
					}
				}
			}
			// every case asserts something, so none can pass by asserting nothing
			if asserted == 0 {
				t.Errorf("%s: asserts nothing", name)
			}
			tally.mu.Lock()
			tally.n++
			if asserted == 0 {
				tally.unasserted++
			}
			if !sound {
				tally.unsound++
			}
			if stop != "" {
				tally.stops[stop]++
			}
			tally.mu.Unlock()
		}
	}
}

// keptOnSource tells if a decision answered keep-source left the object on the source cluster, a Gateway whose class builds nothing on the target
func keptOnSource(r *Result) bool {
	return slices.ContainsFunc(r.Decisions, func(d Decision) bool {
		return strings.HasPrefix(d.Feature, "object/Gateway/") && d.Choose == KeepSource
	})
}

// isLabelOnly tells if a profile's only set is the label keepProfiles writes
func isLabelOnly(p *targetprofile.Profile) bool {
	for _, o := range p.Objects {
		for k := range o.Set {
			if k != "metadata.labels.team" {
				return false
			}
		}
	}
	return true
}

// profName names a profile's variant and sets, for a failure
func profName(p *targetprofile.Profile) string {
	if p == nil {
		return "(no profile)"
	}
	var sets []string
	for _, o := range p.Objects {
		for k, v := range o.Set {
			sets = append(sets, fmt.Sprint(k, "=", v))
		}
	}
	slices.Sort(sets)
	return p.Target.Variant + " " + strings.Join(sets, ",")
}

// keepOracleRoots are the functions the table reads expected exposures by, which TestKeepSourceOracleIndependent walks
var keepOracleRoots = []string{"keepCases", "keepWritten", "keepAsSourceBuilds", "keepServedOn", "selfManagedBuilt", "foreignClass", "keepInternalOnly"}

// the oracle may use only what's declared here, failing closed: any other name, of the package's own code, a package or a field or method, fails TestKeepSourceOracleIndependent
// keepOracleOwn are the package's own names it may use, render applies a result's patches, so it reads what a translation writes, not how a cloud builds it, and the rest are a result's type and exposure's spellings
var keepOracleOwn = []string{"render", "Result", "Patch", "Op", "External", "Internal", "exposureNone"}

// keepOraclePackages are the packages it may use, each with the names it may use of it, none listed for any
var keepOraclePackages = map[string][]string{
	"capability": {"Components", "SchemeUnread"}, "yaml": {"Unmarshal"}, "platform": {"Distribution", "EKS", "AKS", "GKE"}, "unstructured": nil, "strings": nil, "slices": nil, "maps": nil, "strconv": nil, "reflect": nil, "cmp": nil, "testing": nil, "fmt": nil,
}

// keepOracleFields are the fields and methods it may use, of objects, results and its own types
var keepOracleFields = []string{
	// an object's, read with unstructured
	"Object", "GetKind", "GetName", "GetNamespace", "GetAnnotations", "DeepCopy", "GroupVersionKind", "Group",
	// a result's patches and the objects it adds, what a translation writes
	"Patches", "Added", "Delete", "Ops", "Name", "Kind",
	// the oracle's own types, lbService, keepTarget, keepCase and keepShape, and capability.Components
	"ann", "class", "comps", "to", "runs", "lbcDefaults", "brought", "objs", "shows", "objects", "md", "Known", "Names",
	// the test's
	"Helper", "Fatal",
}

// keepOracleBuiltins are the Go builtins and types it may use
var keepOracleBuiltins = []string{"len", "append", "make", "delete", "string", "bool", "int", "any", "error", "nil", "true", "false", "map", "range", "new", "byte", "copy", "panic"}

// check the oracle the table reads expected exposures by uses no production reader or capability YAML, walking every function and variable it uses in the package's test files
// it fails closed, on any name the declarations above don't allow, so a new reader can't slip in by a name no one thought to ban
func TestKeepSourceOracleIndependent(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	// the test files' top-level functions and variables, walked when used, and the names of the package's own code
	testDecls, prodNames := map[string]ast.Node{}, map[string]bool{}
	for _, pkg := range pkgs {
		for name, f := range pkg.Files {
			test := strings.HasSuffix(name, "_test.go")
			add := func(id *ast.Ident, n ast.Node) {
				if test {
					testDecls[id.Name] = n
				} else {
					prodNames[id.Name] = true
				}
			}
			for _, d := range f.Decls {
				switch d := d.(type) {
				case *ast.FuncDecl:
					if d.Recv == nil {
						add(d.Name, d)
					}
				case *ast.GenDecl:
					for _, sp := range d.Specs {
						switch sp := sp.(type) {
						case *ast.ValueSpec:
							for _, id := range sp.Names {
								add(id, sp)
							}
						case *ast.TypeSpec:
							add(sp.Name, sp)
						}
					}
				}
			}
		}
	}
	seen, sels := map[string]bool{}, map[*ast.Ident]bool{}
	var walk func(name, via string)
	walk = func(name, via string) {
		if seen[name] {
			return
		}
		seen[name] = true
		ast.Inspect(testDecls[name], func(n ast.Node) bool {
			switch x := n.(type) {
			// a composite literal's keys are fields
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok && !slices.Contains(keepOracleBuiltins, id.Name) && id.Obj == nil && testDecls[id.Name] == nil && !prodNames[id.Name] {
					sels[id] = true
					if !slices.Contains(keepOracleFields, id.Name) {
						t.Errorf("%s (from %s) uses the field %s", name, via, id.Name)
					}
				}
			case *ast.SelectorExpr:
				sels[x.Sel] = true
				if id, ok := x.X.(*ast.Ident); ok && id.Obj == nil && testDecls[id.Name] == nil && !prodNames[id.Name] {
					allowed, known := keepOraclePackages[id.Name]
					if !known {
						t.Errorf("%s (from %s) uses the package %s", name, via, id.Name)
					} else if allowed != nil && !slices.Contains(allowed, x.Sel.Name) {
						t.Errorf("%s (from %s) uses %s.%s", name, via, id.Name, x.Sel.Name)
					}
					return true
				}
				if !slices.Contains(keepOracleFields, x.Sel.Name) {
					t.Errorf("%s (from %s) uses the field or method %s", name, via, x.Sel.Name)
				}
			case *ast.Ident:
				switch {
				case sels[x], x.Obj != nil && x.Obj.Kind != ast.Fun, x.Name == "_":
				case testDecls[x.Name] != nil:
					walk(x.Name, name)
				case prodNames[x.Name]:
					if !slices.Contains(keepOracleOwn, x.Name) {
						t.Errorf("%s (from %s) uses the package's own %s", name, via, x.Name)
					}
				case keepOraclePackages[x.Name] != nil || slices.Contains(keepOracleBuiltins, x.Name):
				default:
					if _, pkg := keepOraclePackages[x.Name]; !pkg {
						t.Errorf("%s (from %s) uses %s, which nothing declares", name, via, x.Name)
					}
				}
			}
			return true
		})
	}
	for _, r := range keepOracleRoots {
		if testDecls[r] == nil {
			t.Errorf("oracle function %s isn't in a test file", r)
		}
		walk(r, "the table")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
