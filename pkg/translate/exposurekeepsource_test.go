// tests keep-source never changes a Service's, Ingress's or Gateway's exposure, either way, from each cloud to each cloud, with its class or the class's params missing from the export or there
// a source its objects show public stays public, one they show internal stays internal, and one they can't show stays as the source has it within one cloud, and is never made public across clouds
// every case asserts, a decision with no keep-source answered as a person who knows the source would, and the table fails if one doesn't; the keys a self-managed Gateway's controller may copy are TestExposureRuleTableGenerated's

package translate

import (
	"cmp"
	"fmt"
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
func keepCases(t *testing.T, m *capability.Map, from platform.Distribution, lbcScheme string) []keepCase {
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
	if gw := m.For(from).Translate.Gateway; gw != nil {
		for _, cls := range slices.Sorted(maps.Keys(gw.Classes)) {
			add("Gateway "+cls, gw.Classes[cls], gateway(cls, ""))
		}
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
		if gw := tr.Gateway; gw != nil {
			for _, cls := range slices.Sorted(maps.Keys(gw.Classes)) {
				if gw.Classes[cls] == External {
					shapes = append(shapes, keepShape{objects: one(key, map[string]string{"spec.gatewayClassName": cls})})
					break
				}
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

// keepProfiles gives back the target profiles a case is walked with, each shape with no variant named, across clouds, and with each of the target's variants
func keepProfiles(t *testing.T, m *capability.Map, from, to platform.Distribution, c keepCase) []*targetprofile.Profile {
	t.Helper()
	variants := m.For(to).VariantNames()
	if from != to {
		variants = append([]string{""}, variants...)
	}
	var out []*targetprofile.Profile
	for _, v := range variants {
		for _, sh := range keepShapes(m, to, c) {
			if v == "" && sh.ingress == "" && len(sh.objects) == 0 {
				out = append(out, nil)
				continue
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
			out = append(out, profile(t, body))
		}
	}
	return out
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
// it gives back the result, the error of a stop, whether truth reached the translation by an answer, and why no answer could be picked
func keepAnswer(t *testing.T, m *capability.Map, objs []*unstructured.Unstructured, from, to platform.Distribution, src Source, truth string) (r *Result, err error, told bool, stuck string) {
	t.Helper()
	var earlier []Decision
	for range 8 {
		r, err = Translate(objs, from, to, m, earlier, src)
		if err != nil {
			return nil, err, told, ""
		}
		open := r.Undecided()
		if len(open) == 0 {
			return r, nil, told, ""
		}
		ds := slices.Clone(r.Decisions)
		for i := range ds {
			if !slices.ContainsFunc(open, func(d Decision) bool { return d.Feature == ds[i].Feature }) {
				continue
			}
			var pick string
			switch has := func(o string) bool { return slices.Contains(ds[i].Options, o) }; {
			case has(KeepSource):
				pick = KeepSource
			case has(truth):
				pick, told = truth, true
			case has(AllowPlain):
				pick = AllowPlain
			case truth == Internal && has(LeaveOut):
				pick, told = LeaveOut, true
			case has(Equivalent):
				pick = Equivalent
			default:
				return r, nil, told, ds[i].Feature + " offers " + strings.Join(ds[i].Options, ", ")
			}
			ds[i].Choose, ds[i].Previous = pick, ""
		}
		earlier = ds
	}
	t.Fatalf("%s to %s: the answers never settle", from, to)
	return nil, nil, false, ""
}

// keepWritten reads a case's object as a result writes it on the target, by the target's own readers, public, internal, none when it's left out or builds nothing, unsure when they can't tell
// and tells if the settings it's built by are the source's own
// scheme is the target's Load Balancer Controller's default scheme on EKS, read internal, internet-facing or not at all
func keepWritten(t *testing.T, m *capability.Map, c keepCase, r *Result, to platform.Distribution, scheme string) (built string, same bool) {
	t.Helper()
	o := c.objs[0]
	if p := patchFor(r, o.GetKind(), o.GetName()); p != nil && p.Delete {
		return builtNone, false
	}
	out := rendered(t, o, r)
	reads := func(k string) bool {
		return m.ReadsExposure(k) || k == ingressClassAnnotation || isIngress(o) && slices.Contains(m.IngressAnnotationOwners(k), to)
	}
	own := func(ann map[string]string) map[string]string {
		return maps.Collect(func(yield func(string, string) bool) {
			for k, v := range ann {
				if reads(k) && !yield(k, v) {
					return
				}
			}
		})
	}
	same = maps.Equal(own(o.GetAnnotations()), own(out.GetAnnotations()))
	same = same && maps.Equal(own(annotationsAt(o.Object, []string{"spec", "infrastructure", "annotations"})), own(annotationsAt(out.Object, []string{"spec", "infrastructure", "annotations"})))
	for _, f := range [][]string{{"spec", "type"}, {"spec", "loadBalancerClass"}, {"spec", "ingressClassName"}, {"spec", "gatewayClassName"}} {
		was, _, _ := unstructured.NestedFieldNoCopy(o.Object, f...)
		now, _, _ := unstructured.NestedFieldNoCopy(out.Object, f...)
		same = same && reflect.DeepEqual(was, now)
	}
	readAs := func(x string) string {
		return map[string]string{External: builtPublic, Internal: builtInternal}[x] + map[bool]string{true: builtUnsure}[x == ""]
	}
	switch {
	case isService(o):
		typ, _, _ := unstructured.NestedString(out.Object, "spec", "type")
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "loadBalancerClass")
		if typ != "LoadBalancer" && cls == "" {
			return builtNone, same
		}
		ann := map[string]string{}
		// another cloud's keys go unread on the target
		for k, v := range out.GetAnnotations() {
			if m.For(to).Translate.LoadBalancer.IsExposureKey(k) || !slices.ContainsFunc(m.Platforms, func(pl capability.Platform) bool { return pl.Translate.LoadBalancer.IsExposureKey(k) }) {
				ann[k] = v
			}
		}
		if _, ok := m.For(to).Translate.LoadBalancer.ClassDefaults[cls]; cls != "" && !ok {
			return builtNone, same
		}
		// on EKS a Service naming no scheme that the Load Balancer Controller may build takes its default scheme, so it's read with each default the controller may have
		const schemeKey = "service.beta.kubernetes.io/aws-load-balancer-scheme"
		if _, set := ann[schemeKey]; to == platform.EKS && scheme != "" && !set && cls != "eks.amazonaws.com/nlb" {
			var xs []string
			for _, d := range map[string][]string{"internet-facing": {"internet-facing"}, capability.SchemeUnread: {"internal", "internet-facing"}}[scheme] {
				x, _ := m.WrittenExposure(cls, maps.Collect(func(yield func(string, string) bool) {
					for k, v := range ann {
						yield(k, v)
					}
					yield(schemeKey, d)
				}), to)
				xs = append(xs, x)
			}
			if len(xs) > 0 {
				if slices.ContainsFunc(xs, func(x string) bool { return x != xs[0] }) {
					return builtUnsure, same
				}
				return readAs(xs[0]), same
			}
		}
		x, _ := m.WrittenExposure(cls, ann, to)
		return readAs(x), same
	case isGateway(o):
		cls, _, _ := unstructured.NestedString(out.Object, "spec", "gatewayClassName")
		if x := m.GatewayExposure(cls, to); x != "" {
			return readAs(x), same
		}
		if slices.ContainsFunc(m.Platforms, func(pl capability.Platform) bool { return m.GatewayExposure(cls, pl.Distribution) != "" }) {
			return builtUnsure, same
		}
		// a class no platform has is a controller that makes its own Service with the Gateway's infrastructure annotations, read by each controller of the target's that may serve it, whose components aren't known
		xs := generatedCould(to, annotationsAt(out.Object, []string{"spec", "infrastructure", "annotations"}), capability.Components{})
		if len(xs) == 0 || slices.ContainsFunc(xs, func(x string) bool { return x != xs[0] }) {
			return builtUnsure, same
		}
		return xs[0], same
	}
	// the Ingress is read as ingressBuilt reads it, with the class the target's own controller comes with taken to load no params where the variant writes no IngressClass, as translate states it does
	var raw []map[string]any
	for _, x := range c.objs[1:] {
		if p := patchFor(r, x.GetKind(), x.GetName()); p == nil || !p.Delete {
			raw = append(raw, rendered(t, x, r).Object)
		}
	}
	for _, a := range r.Added {
		raw = append(raw, a.Object)
	}
	facts := capability.NewIngressFacts(raw)
	if r.Variant == nil || r.Variant.IngressClass == nil {
		facts.Brought = m.For(to).Translate.Ingress.ClassName
	}
	if to == platform.EKS {
		facts.LBCScheme = scheme
	}
	sv := m.IngressServedBy(out.Object, to, facts)
	if sv == nil || sv.Platform != to {
		// served by none of the target's controllers, its class come over as the source's, the keys of the target's own controllers changed on it are read by nothing
		if from := ingressClassOf(o.Object, capability.NewIngressFacts(rawOf(c.objs[1:]))); from == ingressClassOf(out.Object, facts) {
			was, _, _ := unstructured.NestedFieldNoCopy(o.Object, "spec", "ingressClassName")
			now, _, _ := unstructured.NestedFieldNoCopy(out.Object, "spec", "ingressClassName")
			same = reflect.DeepEqual(was, now) && o.GetAnnotations()[ingressClassAnnotation] == out.GetAnnotations()[ingressClassAnnotation]
		}
		return builtUnsure, same
	}
	return readAs(m.ReadIngressExposure(sv, out.Object, facts).Exposure), same
}

// selfManagedBuilt is what the Service a Gateway's own controller makes with its infrastructure annotations builds on the source, for a Gateway of a class no platform has, empty for any other object
func selfManagedBuilt(m *capability.Map, o *unstructured.Unstructured, from platform.Distribution) string {
	cls, _, _ := unstructured.NestedString(o.Object, "spec", "gatewayClassName")
	if !isGateway(o) || slices.ContainsFunc(m.Platforms, func(pl capability.Platform) bool { return m.GatewayExposure(cls, pl.Distribution) != "" }) {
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

// foreignClass tells if a written Service keeps the source's own class, one no platform's controllers serve, which builds nothing SetDrift can read, so a person's answer can't be checked by what it builds
func foreignClass(m *capability.Map, o *unstructured.Unstructured, r *Result, t *testing.T) bool {
	if !isService(o) {
		return false
	}
	was, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
	now, _, _ := unstructured.NestedString(rendered(t, o, r).Object, "spec", "loadBalancerClass")
	return was != "" && was == now && !slices.ContainsFunc(m.Platforms, func(pl capability.Platform) bool {
		_, ok := pl.Translate.LoadBalancer.ClassDefaults[was]
		return ok
	})
}

// check keep-source, the answer --unmatched keep-source gives, never changes an exposure either way, for every case, every pair of clouds, every target variant across clouds and within one, and every profile shape above
// with the Load Balancer Controller's default scheme read internal, public or not at all, on an EKS source and an EKS target alike
// a decision that offers no keep-source is answered as a person who knows the source's real exposure would, both ways where the export can't show it, so every case is checked, and the table fails if any case runs without an assertion
// within one cloud a source left as it was, or only labeled, asks nothing whose objects show its exposure, the round 7 review's within-EKS public alb Ingress with no IngressClass among them
func TestExposureKeepSourceTable(t *testing.T) {
	t.Parallel()
	m := load(t)
	var mu sync.Mutex
	n, unasserted := 0, 0
	stops := map[string]int{}
	// each scheme and pair of clouds runs in parallel, the totals are checked once all have run
	t.Run("pairs", func(t *testing.T) {
		for _, scheme := range []string{"", "internet-facing", capability.SchemeUnread} {
			for _, from := range lbClouds {
				for _, to := range lbClouds {
					// the controller's default scheme is walked only where an EKS cluster is on either side
					if scheme != "" && from != platform.EKS && to != platform.EKS {
						continue
					}
					t.Run(string(from)+" to "+string(to)+", scheme "+scheme, func(t *testing.T) {
						t.Parallel()
						for _, c := range keepCases(t, m, from, scheme) {
							keepCheck(t, m, c, from, to, scheme, func(asserted bool, stop string) {
								mu.Lock()
								defer mu.Unlock()
								n++
								if !asserted {
									unasserted++
								}
								if stop != "" {
									stops[stop]++
								}
							})
						}
					})
				}
			}
		}
	})
	if unasserted > 0 {
		t.Errorf("%d of %d cases assert nothing", unasserted, n)
	}
	// keep-source's own stop, the profile making a source it can't read build otherwise, is reached
	if stops[keepAsSourceStop] == 0 {
		t.Errorf("no case reaches keep-source's stop that names the target profile, stops %v", stops)
	}
	t.Logf("%d cases, stops %v", n, stops)
}

// keepAsSourceStop is what keep-source's stop says when the target profile makes a source it can't read build otherwise within one cloud
const keepAsSourceStop = "even with the source's own exposure settings written back"

// keepCheck walks one case from cloud from to cloud to, with every profile and every truth a person may know, and checks keep-source keeps its exposure
// done is told, for each, whether it asserted anything and the kind of stop it reached, empty for none
func keepCheck(t *testing.T, m *capability.Map, c keepCase, from, to platform.Distribution, scheme string, done func(asserted bool, stop string)) {
	t.Helper()
	// a source not known to be public or internal is walked with each, as a person who knows it would answer
	truths := []string{c.shows}
	switch c.shows {
	case "":
		truths = []string{Internal, External}
	case exposureNone:
		truths = []string{Internal}
	}
	for _, prof := range keepProfiles(t, m, from, to, c) {
		for _, truth := range truths {
			asserted, stop := 0, ""
			name := c.name + ", " + string(from) + " to " + string(to) + " " + profName(prof) + ", scheme " + scheme + ", truth " + truth
			check := func(ok bool, format string, args ...any) {
				asserted++
				if !ok {
					t.Errorf(name+": "+format, args...)
				}
			}
			src := Source{ComponentsKnown: true, LBCScheme: map[bool]string{true: scheme}[from == platform.EKS], Profile: prof}
			r, err, told, stuck := keepAnswer(t, m, c.objs, from, to, src, truth)
			// an exposure the objects show isn't asked about within one cloud while the profile sets nothing but a label
			if from == to && c.shows != "" && c.shows != exposureNone && (prof == nil || prof.Target.Ingress == nil && isLabelOnly(prof)) {
				r0, err := Translate(c.objs, from, to, m, nil, src)
				check(err == nil && !slices.ContainsFunc(r0.Decisions, func(d Decision) bool { return strings.HasPrefix(d.Feature, ExposureOverrideFeature) }), "asked though its exposure is the source's: %v %+v", err, decisionsOf(r0))
			}
			switch {
			// a stop changes nothing, it writes no overlay, and says what in the profile or the export to change
			case err != nil:
				check(strings.Contains(err.Error(), "can't be applied as written"), "%v", err)
				stop = "other"
				for _, kind := range []string{keepAsSourceStop, "even with", "the export has no such object", "the translation leaves it out"} {
					if strings.Contains(err.Error(), kind) {
						stop = kind
						break
					}
				}
			case stuck != "":
				check(false, "no answer keeps its exposure: %s", stuck)
			default:
				built, same := keepWritten(t, m, c, r, to, scheme)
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
					check(from == to && same || built == builtPublic || keptOnSource(r) || foreignClass(m, c.objs[0], r, t), "public on the source, %s after keep-source", built)
				// not known and not told, within one cloud it keeps the source's own settings, across clouds it's never made public, unless it's a self-managed Gateway whose own Service builds public on the source too
				case "":
					self := selfManagedBuilt(m, c.objs[0], from)
					if from == to {
						check(same || keptOnSource(r) || built != builtUnsure && built == self, "not known on the source, and keep-source changed its settings, built %s", built)
					} else {
						check(built != builtPublic || self == builtPublic, "not known on the source, public after keep-source")
					}
				}
			}
			// every case asserts something, so none can pass by asserting nothing
			if asserted == 0 {
				t.Errorf("%s: asserts nothing", name)
			}
			done(asserted > 0, stop)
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
