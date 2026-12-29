// reads which controller serves an Ingress on its source and the exposure that controller gives it, by the controller's own rules
// an Ingress's class resolves through its IngressClass object's spec.controller, not its name, and an exposure is public only when that controller's rules say so for certain
// a setting the export can't show, like a controller-wide private IP, makes the reading a question for the user, never a public default

package capability

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// the rules an IngressReader's reads names, each a controller's own way of deciding exposure
const (
	// ReadsLBC is the AWS Load Balancer Controller's and EKS Auto Mode's: IngressClassParams.spec.scheme first, else the scheme annotation, agreed across the IngressGroup
	ReadsLBC = "lbc"
	// ReadsAGIC is the Application Gateway Ingress Controller's: use-private-ip as strconv.ParseBool reads it, ORed with the controller-wide USE_PRIVATE_IP
	ReadsAGIC = "agic"
	// ReadsAppRouting is AKS application routing's: the loadBalancerAnnotations of the NginxIngressController that owns the class
	ReadsAppRouting = "app-routing"
	// ReadsClass is a controller whose class name alone says the exposure, like GKE's gce and gce-internal
	ReadsClass = "class"
)

// IngressReader is one Ingress controller of a platform and how it decides an Ingress's exposure
type IngressReader struct {
	// Controller is the spec.controller of the IngressClasses it serves, a prefix when Prefix is set, empty for a controller that reads only the class annotation, like GKE's
	Controller string `json:"controller,omitempty"`
	Prefix     bool   `json:"prefix,omitempty"`
	// Classes are the class names it serves when the export holds no IngressClass of that name, the kubernetes.io/ingress.class value it matches and the IngressClass its install creates
	Classes []string `json:"classes,omitempty"`
	// Reads is its rule, one of the Reads constants
	Reads string `json:"reads"`
	// Params are the API groups of the IngressClassParams it reads, for reads lbc
	Params []string `json:"params,omitempty"`
	// InternalClasses and ExternalClasses say the exposure by the class name, for reads class
	InternalClasses []string `json:"internalClasses,omitempty"`
	ExternalClasses []string `json:"externalClasses,omitempty"`
	// Classless is the exposure it gives an Ingress that names no class at all, empty when it doesn't serve one
	Classless string `json:"classless,omitempty"`
}

// serves tells if the reader is the controller an IngressClass names
func (r *IngressReader) serves(ctl string) bool {
	if r.Controller == "" {
		return false
	}
	if r.Prefix {
		return strings.HasPrefix(ctl, r.Controller)
	}
	return ctl == r.Controller
}

// IngressFacts are the objects of an export that an Ingress's controller reads besides the Ingress itself
type IngressFacts struct {
	// Classes are the IngressClasses, by name
	Classes map[string]map[string]any
	// Params are the IngressClassParams, by API group and name, like elbv2.k8s.aws/internal
	Params map[string]map[string]any
	// Nginx are application routing's NginxIngressControllers, by the spec.ingressClassName each serves
	Nginx map[string]map[string]any
	// Ingresses are every Ingress, for the members of an IngressGroup
	Ingresses []map[string]any
	// NoExport says theres no export to read, as for diff, which compares Ingresses alone, so a class's IngressClass is taken to load no params rather than asked about
	NoExport bool
}

// NewIngressFacts takes an export's objects and gives back the facts its Ingresses' controllers read
func NewIngressFacts(objs []map[string]any) *IngressFacts {
	f := &IngressFacts{Classes: map[string]map[string]any{}, Params: map[string]map[string]any{}, Nginx: map[string]map[string]any{}}
	for _, o := range objs {
		api, _ := str(o, "apiVersion")
		group, _, _ := strings.Cut(api, "/")
		if !strings.Contains(api, "/") {
			group = ""
		}
		kind, _ := str(o, "kind")
		name, _ := str(o, "metadata", "name")
		switch {
		case group == "networking.k8s.io" && kind == "IngressClass":
			f.Classes[name] = o
		case group == "networking.k8s.io" && kind == "Ingress":
			f.Ingresses = append(f.Ingresses, o)
		case kind == "IngressClassParams":
			f.Params[group+"/"+name] = o
		case group == "approuting.kubernetes.azure.com" && kind == "NginxIngressController":
			cls, _ := str(o, "spec", "ingressClassName")
			f.Nginx[cls] = o
		}
	}
	return f
}

// IngressServed is the controller that serves an Ingress on its source, as its class resolves
type IngressServed struct {
	// Platform is the platform whose controller it is
	Platform platform.Distribution
	// Reader is the controller's entry in that platform's YAML, nil for a controller the platform owns but SetDrift has no rule for
	Reader *IngressReader
	// Class is the class as the controller resolves it, empty for an Ingress that names none
	Class string
	// Controller is the IngressClass's spec.controller, empty when the class resolved by name alone
	Controller string
	// ClassObject is the IngressClass, nil when the export doesn't hold it or the class annotation named it
	ClassObject map[string]any
	// ByAnnotation says the kubernetes.io/ingress.class annotation named the class, which every controller reads before spec.ingressClassName
	ByAnnotation bool
	// By says how the class resolved, for the README
	By string
}

// IngressServedBy takes an Ingress, its source platform, empty when unknown, and the export's facts, and gives back the controller that serves it there, nil when no platform's controller does, like one of a self-managed nginx
// the kubernetes.io/ingress.class annotation comes first, as the AWS Load Balancer Controller and ingress-gce read it
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L232-L266
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L331-L354
// then spec.ingressClassName through the IngressClass object, whatever its name, then the cluster's default IngressClass, then the source's controller for an Ingress naming no class
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L74-L114
func (m *Map) IngressServedBy(ing map[string]any, src platform.Distribution, f *IngressFacts) *IngressServed {
	if f == nil {
		f = &IngressFacts{}
	}
	ann := mapAt(ing, "metadata", "annotations")
	if v, ok := ann["kubernetes.io/ingress.class"].(string); ok && v != "" {
		// a class named by annotation is matched by its value, no controller loads an IngressClass for it
		if s := m.byName(v); s != nil {
			s.ByAnnotation, s.By = true, "class "+v
			return s
		}
		return nil
	}
	cls, named := str(ing, "spec", "ingressClassName")
	if !named || cls == "" {
		// a class-less Ingress takes the cluster's default IngressClass where the export holds one
		for _, name := range slices.Sorted(maps.Keys(f.Classes)) {
			if a, _ := str(f.Classes[name], "metadata", "annotations", "ingressclass.kubernetes.io/is-default-class"); a == "true" {
				if s := m.byClass(name, f.Classes[name]); s != nil {
					s.By = "no class, so the default IngressClass " + name + " (" + s.Controller + ")"
					return s
				}
			}
		}
		// and the source's own controller, like ingress-gce, serves one that names none
		if p := m.For(src); p != nil && src != "" {
			for i := range p.Translate.Ingress.Controllers {
				r := &p.Translate.Ingress.Controllers[i]
				if r.Classless != "" {
					return &IngressServed{Platform: src, Reader: r, By: "no class, which " + p.Name + "'s own controller serves"}
				}
			}
		}
		return nil
	}
	// the IngressClass object decides, by its controller, so a class of any name is its controller's
	if o, ok := f.Classes[cls]; ok {
		s := m.byClass(cls, o)
		if s != nil {
			s.By = "class " + cls + " of controller " + s.Controller
		}
		return s
	}
	// with no IngressClass in the export, only a class name a platform's controller serves by itself is known
	if s := m.byName(cls); s != nil {
		s.By = "class " + cls
		return s
	}
	return nil
}

// byClass takes an IngressClass and gives back the controller its spec.controller names, nil when its no platform's
func (m *Map) byClass(cls string, o map[string]any) *IngressServed {
	ctl, _ := str(o, "spec", "controller")
	for i := range m.Platforms {
		p := &m.Platforms[i]
		for j := range p.Translate.Ingress.Controllers {
			if r := &p.Translate.Ingress.Controllers[j]; r.serves(ctl) {
				return &IngressServed{Platform: p.Distribution, Reader: r, Class: cls, Controller: ctl, ClassObject: o}
			}
		}
	}
	// a controller a platform's markers own but no reader covers is that platform's, with no rule to read it by
	if owners := m.IngressControllerOwners(ctl); len(owners) > 0 {
		return &IngressServed{Platform: owners[0], Class: cls, Controller: ctl, ClassObject: o}
	}
	return nil
}

// byName takes a class name and gives back the controller that serves it with no IngressClass, nil when no platform's does
func (m *Map) byName(cls string) *IngressServed {
	for i := range m.Platforms {
		p := &m.Platforms[i]
		for j := range p.Translate.Ingress.Controllers {
			if r := &p.Translate.Ingress.Controllers[j]; slices.Contains(r.Classes, cls) {
				return &IngressServed{Platform: p.Distribution, Reader: r, Class: cls, Controller: r.Controller}
			}
		}
	}
	return nil
}

// IngressControllerPlatforms gives back the platforms an IngressClass's controller belongs to, by their readers and their markers
func (m *Map) IngressControllerPlatforms(ctl string) []platform.Distribution {
	out := m.IngressControllerOwners(ctl)
	for i := range m.Platforms {
		p := &m.Platforms[i]
		if slices.Contains(out, p.Distribution) {
			continue
		}
		if slices.ContainsFunc(p.Translate.Ingress.Controllers, func(r IngressReader) bool { return r.serves(ctl) }) {
			out = append(out, p.Distribution)
		}
	}
	return out
}

// ReadIngressExposure takes the controller serving an Ingress, the Ingress and the export's facts, and gives back its exposure, what it went by, and, when it can't be read for certain, empty and why
// internal is read whenever the rules allow nothing more public, external only when they say so for certain
func (m *Map) ReadIngressExposure(s *IngressServed, ing map[string]any, f *IngressFacts) (exposure, source, why string) {
	if f == nil {
		f = &IngressFacts{}
	}
	if s.Reader == nil {
		return "", s.By, fmt.Sprintf("Its controller %s is %s's, and SetDrift has no rule for how it decides exposure", s.Controller, m.name(s.Platform))
	}
	switch s.Reader.Reads {
	case ReadsLBC:
		return m.lbcExposure(s, ing, f)
	case ReadsAGIC:
		return agicExposure(s, ing)
	case ReadsAppRouting:
		return appRoutingExposure(s, f)
	case ReadsClass:
		switch {
		case s.Class == "" && s.Reader.Classless != "":
			return s.Reader.Classless, s.By, ""
		case slices.Contains(s.Reader.InternalClasses, s.Class):
			return "internal", s.By, ""
		case slices.Contains(s.Reader.ExternalClasses, s.Class):
			return "external", s.By, ""
		}
		return "", s.By, "Its class " + s.Class + " is one whose exposure SetDrift doesn't know"
	}
	return "", s.By, "Its controller's rule " + s.Reader.Reads + " isn't one SetDrift reads"
}

// lbcScheme is one IngressGroup member's explicit scheme, known says the export shows where it comes from
type lbcScheme struct {
	scheme, by string
	known      bool
}

// lbcExposure reads an Ingress's scheme as the AWS Load Balancer Controller builds it
// a member's IngressClassParams.spec.scheme comes before its scheme annotation, and the explicit schemes of every member of its IngressGroup must agree, else no load balancer is built
// with none explicit its the controller's --default-load-balancer-scheme, internal unless set otherwise, the safe reading
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L268-L291
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/config/controller_config.go#L193-L194
func (m *Map) lbcExposure(s *IngressServed, ing map[string]any, f *IngressFacts) (string, string, string) {
	group, own := m.lbcGroup(s, ing, f)
	members := []map[string]any{ing}
	if group != "" {
		members = nil
		for _, o := range f.Ingresses {
			ms := m.IngressServedBy(o, "", f)
			if ms == nil || ms.Reader == nil || ms.Reader.Reads != ReadsLBC {
				continue
			}
			if g, _ := m.lbcGroup(ms, o, f); g == group {
				members = append(members, o)
			}
		}
		// the Ingress itself is a member, whether or not the export's list holds it
		if !slices.ContainsFunc(members, func(o map[string]any) bool { return sameObject(o, ing) }) {
			members = append(members, ing)
		}
	}
	var explicit []lbcScheme
	unknown := ""
	for _, o := range members {
		ms := s
		if !sameObject(o, ing) {
			ms = m.IngressServedBy(o, "", f)
		}
		sc := m.lbcMemberScheme(ms, o, f, group != "")
		// a member whose params the export can't show counts its annotation, but its reading isn't certain
		if !sc.known {
			_, _, unknown = m.lbcParams(ms, f)
		}
		if sc.scheme != "" {
			explicit = append(explicit, sc)
		}
	}
	where := own
	if group != "" {
		where = "IngressGroup " + group
	}
	schemes := map[string]bool{}
	var by []string
	for _, e := range explicit {
		schemes[e.scheme] = true
		by = append(by, e.by)
	}
	slices.Sort(by)
	by = slices.Compact(by)
	switch {
	case len(schemes) > 1:
		return "", strings.Join(by, ", "), fmt.Sprintf("The schemes in %s conflict (%s), so the AWS Load Balancer Controller builds no load balancer for it", where, strings.Join(by, ", "))
	case len(schemes) == 1:
		v := explicit[0].scheme
		switch {
		case v == "internal":
			return "internal", strings.Join(by, ", "), ""
		case v != "internet-facing":
			return "", strings.Join(by, ", "), fmt.Sprintf("Its scheme %q isn't one the AWS Load Balancer Controller takes, so it builds no load balancer for it", v)
		case unknown != "":
			return "", strings.Join(by, ", ") + ", and " + unknown, fmt.Sprintf("%s reads internet-facing, but %s, so whether it's public can't be read for certain", where, unknown)
		}
		return "external", strings.Join(by, ", "), ""
	}
	// nothing the export shows sets a scheme, so its the controller's default, internal, or one the unseen params set, and internal is the safe reading
	if unknown != "" {
		return "internal", "no scheme set, the AWS Load Balancer Controller's default, and " + unknown + ", so the safe reading", ""
	}
	return "internal", "no scheme set, the AWS Load Balancer Controller's default", ""
}

// lbcMemberScheme reads one IngressGroup member's explicit scheme, its IngressClassParams' first
// in a group the member's namespace/name leads what it went by
func (m *Map) lbcMemberScheme(s *IngressServed, ing map[string]any, f *IngressFacts, inGroup bool) lbcScheme {
	ref := ""
	if inGroup {
		ref = objectRef(ing) + " "
	}
	params, known, why := m.lbcParams(s, f)
	// params the export can't show may set the scheme over the annotation, so only an annotation reading internal, the safe side, still counts
	if !known {
		if v, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/scheme"); ok {
			return lbcScheme{scheme: v, by: ref + "alb.ingress.kubernetes.io/scheme: " + v, known: v == "internal"}
		}
		return lbcScheme{by: why}
	}
	if params != nil {
		if v, ok := str(params, "spec", "scheme"); ok && v != "" {
			name, _ := str(params, "metadata", "name")
			return lbcScheme{scheme: v, by: "IngressClassParams " + name + " scheme: " + v, known: true}
		}
	}
	if v, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/scheme"); ok {
		return lbcScheme{scheme: v, by: ref + "alb.ingress.kubernetes.io/scheme: " + v, known: true}
	}
	return lbcScheme{known: true}
}

// lbcParams gives back the IngressClassParams an LBC class loads, nil when it loads none, and whether the export shows that, with why not
func (m *Map) lbcParams(s *IngressServed, f *IngressFacts) (map[string]any, bool, string) {
	// a class named by annotation loads no IngressClass, so no params
	if s == nil || s.ByAnnotation {
		return nil, true, ""
	}
	if s.ClassObject == nil && f.NoExport {
		return nil, true, ""
	}
	if s.ClassObject == nil {
		return nil, false, "the IngressClass " + s.Class + " isn't in the export, and its IngressClassParams may set the scheme"
	}
	ref := mapAt(s.ClassObject, "spec", "parameters")
	if ref == nil {
		return nil, true, ""
	}
	group, _ := ref["apiGroup"].(string)
	kind, _ := ref["kind"].(string)
	name, _ := ref["name"].(string)
	if kind != "IngressClassParams" || !slices.Contains(s.Reader.Params, group) {
		return nil, false, "the IngressClass " + s.Class + " names parameters " + kind + " " + group + " the controller doesn't load"
	}
	p, ok := f.Params[group+"/"+name]
	if !ok {
		return nil, false, "the IngressClassParams " + name + " of class " + s.Class + " isn't in the export"
	}
	return p, true, ""
}

// lbcGroup gives back an Ingress's explicit IngressGroup, empty for its own implicit one, with its namespace/name
func (m *Map) lbcGroup(s *IngressServed, ing map[string]any, f *IngressFacts) (string, string) {
	if p, known, _ := m.lbcParams(s, f); known && p != nil {
		if g, ok := str(p, "spec", "group", "name"); ok && g != "" {
			return g, "Ingress " + objectRef(ing)
		}
	}
	if g, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/group.name"); ok && g != "" {
		return g, "Ingress " + objectRef(ing)
	}
	return "", "Ingress " + objectRef(ing)
}

// agicExposure reads an Ingress's exposure as the Application Gateway Ingress Controller builds it
// use-private-ip is read with strconv.ParseBool, so True, 1 and t are private too, and its ORed with the controller-wide USE_PRIVATE_IP, which no Ingress shows
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/annotations/ingress_annotations.go#L250-L253
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/annotations/ingress_annotations.go#L327-L339
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/appgw/ingress_rules.go#L74-L76
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/environment/environment.go#L212
func agicExposure(s *IngressServed, ing map[string]any) (string, string, string) {
	const k = "appgw.ingress.kubernetes.io/use-private-ip"
	v, set := str(ing, "metadata", "annotations", k)
	if b, err := strconv.ParseBool(v); set && err == nil && b {
		return "internal", k + ": " + v, ""
	}
	by := s.By
	if set {
		by = k + ": " + v
	}
	return "", by, "The Application Gateway Ingress Controller makes it private when its controller-wide USE_PRIVATE_IP (the Helm value appgw.usePrivateIP) is true, and the export doesn't show that setting"
}

// appRoutingExposure reads an Ingress's exposure from the NginxIngressController that serves its class, as AKS application routing builds it
// its Service takes the controller's loadBalancerAnnotations, and Azure's cloud provider makes it internal only for azure-load-balancer-internal exactly "true"
// the default controller's annotations follow the cluster's default controller type, which the add-on writes onto it
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/default.go#L93-L102
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/nginx_ingress_controller.go#L526-L566
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/azure_loadbalancer.go#L4327-L4333
// https://learn.microsoft.com/azure/aks/app-routing-nginx-configuration#control-the-default-nginx-ingress-controller-configuration read 2026-12-29
func appRoutingExposure(s *IngressServed, f *IngressFacts) (string, string, string) {
	const k = "service.beta.kubernetes.io/azure-load-balancer-internal"
	nic, ok := f.Nginx[s.Class]
	if !ok {
		return "", s.By, "The NginxIngressController serving class " + s.Class + " isn't in the export, and its loadBalancerAnnotations, or the cluster's default controller type (--app-routing-default-nginx-controller), decide whether it's internal"
	}
	name, _ := str(nic, "metadata", "name")
	if v, _ := str(nic, "spec", "loadBalancerAnnotations", k); v == "true" {
		return "internal", "NginxIngressController " + name + " " + k + ": true", ""
	}
	return "external", "NginxIngressController " + name + ", whose load balancer isn't internal", ""
}

// sameObject tells if two objects have the same namespace and name
func sameObject(a, b map[string]any) bool {
	return objectRef(a) == objectRef(b)
}

// objectRef gives back an object's namespace/name
func objectRef(o map[string]any) string {
	ns, _ := str(o, "metadata", "namespace")
	n, _ := str(o, "metadata", "name")
	return ns + "/" + n
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
