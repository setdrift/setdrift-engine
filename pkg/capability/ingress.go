// reads which controller serves an Ingress on its source and the exposure that controller gives it, by the controller's own rules
// an Ingress's class resolves through its IngressClass object's spec.controller, not its name, and an exposure is public only when that controller's rules say so for certain
// a setting the export can't show, like a controller-wide private IP, makes the reading a question for the user, never a public default

package capability

import (
	"fmt"
	"maps"
	"regexp"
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

// the prefixes of the decisions an Ingress whose exposure can't be read is asked by
const (
	// IngressClassFeature is the decision for a class whose controller-wide setting the export can't show, like AGIC's USE_PRIVATE_IP
	IngressClassFeature = "ingress-class/"
	// IngressGroupFeature is the decision for an AWS Load Balancer Controller IngressGroup, whose members share one load balancer
	IngressGroupFeature = "ingress-group/"
)

// IngressReader is one Ingress controller of a platform and how it decides an Ingress's exposure
type IngressReader struct {
	// Controller is the spec.controller of the IngressClasses it serves, a prefix when Prefix is set, empty for a controller that reads only the class annotation, like GKE's
	Controller string `json:"controller,omitempty"`
	Prefix     bool   `json:"prefix,omitempty"`
	// Annotations are the kubernetes.io/ingress.class values it serves
	Annotations []string `json:"annotations,omitempty"`
	// Classes are the IngressClasses its install creates, which it serves by ingressClassName when the export doesn't hold them
	Classes []string `json:"classes,omitempty"`
	// OnlyClasses says an IngressClass of its controller is served only under one of Classes' names, as AGIC serves only its configured class name
	OnlyClasses bool `json:"onlyClasses,omitempty"`
	// Reads is its rule, one of the Reads constants
	Reads string `json:"reads"`
	// Params are the API groups of the IngressClassParams it reads, for reads lbc
	Params []string `json:"params,omitempty"`
	// ParamsGroupOnly says it takes an IngressGroup only from IngressClassParams' spec.group.name, never the group.name annotation, as EKS Auto Mode
	ParamsGroupOnly bool `json:"paramsGroupOnly,omitempty"`
	// InternalClasses and ExternalClasses say the exposure by the class name, for reads class
	InternalClasses []string `json:"internalClasses,omitempty"`
	ExternalClasses []string `json:"externalClasses,omitempty"`
	// Flagged are classes it serves only when a controller flag the export can't show is on, by class, the flag named
	Flagged map[string]string `json:"flagged,omitempty"`
	// Classless is the exposure it gives an Ingress that names no class at all, empty when it doesn't serve one
	Classless string `json:"classless,omitempty"`
	// Addon is the cloud add-on the controller runs as, as the cloud inventory names it, with it off the controller serves nothing, empty for one that isn't an add-on
	Addon string `json:"addon,omitempty"`
	// Access are its keys that narrow who can reach the Ingress, read in access.go
	Access []AccessKey `json:"access,omitempty"`
	// Family are the prefixes of every Ingress annotation it reads, every reader has one, ExposureKeys those it reads for exposure, Settings those that only configure its load balancer, a key ending in . or - a prefix
	// an annotation of the family it doesn't read by any list is one SetDrift doesn't know, which may narrow who connects, so its asked about, an unknown key fails closed
	Family       []string `json:"family,omitempty"`
	ExposureKeys []string `json:"exposureKeys,omitempty"`
	Settings     []string `json:"settings,omitempty"`
	// Like is the controller whose keys it reads too, less Ignores and with its params fields renamed, as EKS Auto Mode reads the AWS Load Balancer Controller's, filled in by Load
	Like    string            `json:"like,omitempty"`
	Ignores *ReaderIgnores    `json:"ignores,omitempty"`
	Renames map[string]string `json:"renames,omitempty"`
	// HTTPS are its keys that make an Ingress refuse or redirect plain HTTP, the first that's on decides
	HTTPS []HTTPSKey `json:"https,omitempty"`
	// ParamsRead are the IngressClassParams spec fields read for its exposure, ParamsSettings those that only configure its load balancer, which are listed as dropped
	// any other field is one SetDrift doesn't model, so it counts as an access control, never deleted unread
	ParamsRead     []string `json:"paramsRead,omitempty"`
	ParamsSettings []string `json:"paramsSettings,omitempty"`
	// FrontendConfig is the object an Ingress names that can redirect its plain HTTP, like GKE's FrontendConfig
	FrontendConfig *FrontendConfig `json:"frontendConfig,omitempty"`
	// BackendProtocol is where it reads the protocol it speaks to backends, HealthCheckPath the annotation holding its health check path
	BackendProtocol *BackendProtocol `json:"backendProtocol,omitempty"`
	HealthCheckPath string           `json:"healthCheckPath,omitempty"`
}

// ReaderIgnores are the annotations and params fields of the reader it's like that a reader doesn't read
type ReaderIgnores struct {
	Annotations []string `json:"annotations,omitempty"`
	Params      []string `json:"params,omitempty"`
}

// keyIn tells if an annotation is one of the keys, a key ending in . or - a prefix
func keyIn(keys []string, k string) bool {
	return slices.ContainsFunc(keys, func(s string) bool {
		if strings.HasSuffix(s, ".") || strings.HasSuffix(s, "-") {
			return strings.HasPrefix(k, s)
		}
		return s == k
	})
}

// ReadsAnnotation tells if the reader reads an Ingress annotation by any of its lists, or ignores it knowingly
func (r *IngressReader) ReadsAnnotation(k string) bool {
	if IsAccessKey(r.Access, k) || keyIn(r.ExposureKeys, k) || keyIn(r.Settings, k) || k == r.HealthCheckPath {
		return true
	}
	if r.Ignores != nil && keyIn(r.Ignores.Annotations, k) {
		return true
	}
	if r.BackendProtocol != nil && r.BackendProtocol.Annotation == k {
		return true
	}
	if r.FrontendConfig != nil && r.FrontendConfig.Annotation == k {
		return true
	}
	return slices.ContainsFunc(r.HTTPS, func(h HTTPSKey) bool { return h.Key == k })
}

// Unread tells if an Ingress annotation is of the reader's family and read by none of its lists
func (r *IngressReader) Unread(k string) bool {
	return r.InFamily(k) && !r.ReadsAnnotation(k)
}

// InFamily tells if an Ingress annotation begins with one of the reader's family prefixes
func (r *IngressReader) InFamily(k string) bool {
	return slices.ContainsFunc(r.Family, func(p string) bool { return strings.HasPrefix(k, p) })
}

// Lost gives back the annotations and params fields set that the reader it's like reads and it doesn't, an old name of a renamed field too, each with what it did
func (r *IngressReader) Lost(base *IngressReader, ann map[string]string, params map[string]any) []AccessHit {
	if r.Ignores == nil && len(r.Renames) == 0 {
		return nil
	}
	var out []AccessHit
	for _, k := range sortedKeys(ann) {
		if r.Ignores == nil || !keyIn(r.Ignores.Annotations, k) || !base.ReadsAnnotation(k) || !base.setsAnnotation(k, ann[k]) {
			continue
		}
		out = append(out, AccessHit{Key: k, What: base.what(k)})
	}
	// a renamed field may sit below another, like subnets.tags, or in each item of a list, like listeners' listenerAttributes
	for _, f := range slices.Sorted(maps.Keys(r.Renames)) {
		if setPath(params, strings.Split(f, ".")) {
			out = append(out, AccessHit{Key: "params." + f, What: "is a field its params call " + r.Renames[f]})
		}
	}
	for _, f := range slices.Sorted(maps.Keys(params)) {
		if _, renamed := r.Renames[f]; renamed || !setField(params, f) {
			continue
		}
		if r.Ignores != nil && slices.Contains(r.Ignores.Params, f) {
			if i := slices.IndexFunc(base.Access, func(a AccessKey) bool { return a.Params == f }); i >= 0 && !ReadParamsSet(params, f, base.Access[i].Open) {
				continue
			}
			out = append(out, AccessHit{Key: "params." + f, What: "is a field its params don't have"})
		}
	}
	return out
}

// setPath tells if a field is set at a path below a params spec, any item of a list on the way counting
func setPath(spec map[string]any, path []string) bool {
	if len(path) == 1 {
		return setField(spec, path[0])
	}
	switch v := spec[path[0]].(type) {
	case map[string]any:
		return setPath(v, path[1:])
	case []any:
		for _, item := range v {
			if m, ok := item.(map[string]any); ok && setPath(m, path[1:]) {
				return true
			}
		}
	}
	return false
}

// setsAnnotation tells if an annotation's value turns on what the reader reads it for, an open value or a false bool doesn't
func (r *IngressReader) setsAnnotation(k, v string) bool {
	for _, a := range r.Access {
		if a.matches(k) {
			return !slices.Contains(a.Open, v) && strings.TrimSpace(v) != ""
		}
	}
	for _, h := range r.HTTPS {
		if h.Key == k && h.Bool != "" {
			want, _ := strconv.ParseBool(h.Bool)
			got, err := strconv.ParseBool(v)
			return err == nil && got == want
		}
	}
	return strings.TrimSpace(v) != ""
}

// what says what an annotation does, for a decision
func (r *IngressReader) what(k string) string {
	for _, a := range r.Access {
		if a.matches(k) {
			return a.What
		}
	}
	return "is read by " + r.Controller
}

// derive fills in a reader like another from that one's lists, less what it ignores and with its params fields renamed
func (r *IngressReader) derive(base *IngressReader) {
	ignored := func(key, params string) bool {
		if r.Ignores == nil {
			return false
		}
		return (key != "" && keyIn(r.Ignores.Annotations, key)) || (params != "" && slices.Contains(r.Ignores.Params, params))
	}
	rename := func(f string) string {
		if to, ok := r.Renames[f]; ok {
			return to
		}
		return f
	}
	var access []AccessKey
	for _, a := range base.Access {
		if ignored(a.Key, a.Params) {
			continue
		}
		a.Params = rename(a.Params)
		if a.Params != "" && slices.ContainsFunc(access, func(b AccessKey) bool { return b.Params == a.Params }) {
			continue
		}
		access = append(access, a)
	}
	var https []HTTPSKey
	for _, h := range base.HTTPS {
		if ignored(h.Key, h.Params) {
			continue
		}
		h.Params = rename(h.Params)
		https = append(https, h)
	}
	keep := func(keys []string) []string {
		var out []string
		for _, k := range keys {
			if !ignored(k, "") {
				out = append(out, k)
			}
		}
		return out
	}
	r.Access, r.HTTPS = access, https
	r.Family, r.ExposureKeys, r.Settings = base.Family, keep(base.ExposureKeys), keep(base.Settings)
	r.HealthCheckPath, r.BackendProtocol = base.HealthCheckPath, base.BackendProtocol
	r.ParamsRead = base.ParamsRead
	for _, f := range base.ParamsSettings {
		r.ParamsSettings = append(r.ParamsSettings, rename(f))
	}
}

// FrontendConfig is an object in the Ingress's namespace, named in an annotation, that configures its frontend, as GKE's FrontendConfig
type FrontendConfig struct {
	Annotation string `json:"annotation"`
	Group      string `json:"group"`
	Kind       string `json:"kind"`
	// Redirect is the dotted spec field that, true, redirects plain HTTP to HTTPS
	Redirect string `json:"redirect"`
	// Settings are its other spec fields, by name, what each does, for a note, any field not here or in Redirect is one SetDrift doesn't model
	Settings map[string]string `json:"settings,omitempty"`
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
	// NoClasses says the objects read hold no IngressClass at all for certain, a snapshot that read every IngressClass, so a class's IngressClass is taken to load no params rather than asked about
	// diff reads with it, translate never does
	NoClasses bool
	// Brought is the IngressClass the target's own controller comes with and loads no params by, like the AWS Load Balancer Controller chart's alb, the class a translation writes, read only where the objects don't hold it
	// translate sets it for the target, never for a class the target profile names
	Brought string
	// LBCScheme is the AWS Load Balancer Controller's default scheme, as LBCScheme reads it
	LBCScheme string
	// Addons are the source's cloud add-ons that are on, from its cloud inventory, AddonsRead tells if the inventory read them
	Addons     []string
	AddonsRead bool
}

// the states IngressAddon gives back for a controller that runs as a cloud add-on
const (
	AddonOn      = "on"
	AddonOff     = "off"
	AddonUnknown = "unknown"
)

// IngressAddon takes the controller serving an Ingress, the source platform and the facts, and tells if the cloud add-on it runs as is on, off or unknown, empty when it doesn't run as one
// a controller run as an add-on serves nothing while the add-on is off, like GKE's Ingress controller and its HttpLoadBalancing add-on
func (m *Map) IngressAddon(s *IngressServed, src platform.Distribution, f *IngressFacts) string {
	if s == nil || s.Reader == nil || s.Reader.Addon == "" || s.Platform != src {
		return ""
	}
	switch {
	case f == nil || !f.AddonsRead:
		return AddonUnknown
	case slices.Contains(f.Addons, s.Reader.Addon):
		return AddonOn
	}
	return AddonOff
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
	f.LBCScheme = LBCScheme(objs)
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
	// Unsure says why which controller serves it can't be told, like several IngressClasses marked default
	Unsure string
	// By says how the class resolved, for the README
	By string
}

// IngressServedBy takes an Ingress, its source platform, empty when unknown, and the export's facts, and gives back the controller that serves it there, nil when no platform's controller does, like one of a self-managed nginx
// the kubernetes.io/ingress.class annotation comes first, as the AWS Load Balancer Controller, AGIC and ingress-gce read it
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L232-L266
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/k8scontext/context.go#L953-L975
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L331-L354
// then spec.ingressClassName through the IngressClass object, whatever its name, then for one naming no class the source's own controller and the cluster's default IngressClass
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L55-L114
func (m *Map) IngressServedBy(ing map[string]any, src platform.Distribution, f *IngressFacts) *IngressServed {
	if f == nil {
		f = &IngressFacts{}
	}
	ann := mapAt(ing, "metadata", "annotations")
	v, hasAnn := ann["kubernetes.io/ingress.class"].(string)
	if hasAnn && v != "" {
		// a class named by annotation is matched by its value, no controller loads an IngressClass for it
		if s := m.byAnnotation(v, f); s != nil {
			s.ByAnnotation, s.By = true, "class "+v
			return s
		}
		return nil
	}
	// an empty annotation is still the LBC's to judge, it matches no class, so the LBC never serves it
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L234-L245
	skip := func(r *IngressReader) bool { return hasAnn && r.Reads == ReadsLBC }
	cls, named := str(ing, "spec", "ingressClassName")
	if !named {
		// ingress-gce serves an Ingress with no class annotation, or an empty one, and a nil ingressClassName
		// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L339-L344
		if p := m.For(src); p != nil && src != "" {
			for i := range p.Translate.Ingress.Controllers {
				if r := &p.Translate.Ingress.Controllers[i]; r.Classless != "" {
					return &IngressServed{Platform: src, Reader: r, By: "no class, which " + p.Name + "'s own controller serves"}
				}
			}
		}
		// else the cluster's default IngressClass, and with several marked default the LBC serves none and refuses the Ingress
		// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/class_loader.go#L55-L72
		var defs []string
		for _, name := range slices.Sorted(maps.Keys(f.Classes)) {
			if a, _ := str(f.Classes[name], "metadata", "annotations", "ingressclass.kubernetes.io/is-default-class"); a == "true" {
				defs = append(defs, name)
			}
		}
		for _, name := range defs {
			if s := m.byClass(name, f.Classes[name], skip); s != nil {
				if len(defs) > 1 {
					s.Unsure = "Several IngressClasses are marked default (" + strings.Join(defs, ", ") + "), so the AWS Load Balancer Controller refuses an Ingress naming no class, and which controller takes it can't be told"
					s.By = "no class, with several default IngressClasses"
					return s
				}
				s.By = "no class, so the default IngressClass " + name + " (" + s.Controller + ")"
				return s
			}
		}
		return nil
	}
	// the IngressClass object decides, by its controller, so a class of any name is its controller's
	if o, ok := f.Classes[cls]; ok {
		s := m.byClass(cls, o, skip)
		if s != nil {
			s.By = "class " + cls + " of controller " + s.Controller
		}
		return s
	}
	// with no IngressClass in the export, only the class an IngressClass-reading controller's install creates is known
	// a controller that reads only the annotation, like ingress-gce, serves no Ingress by its ingressClassName
	if s := m.byName(cls, f, skip); s != nil {
		s.By = "class " + cls
		return s
	}
	return nil
}

// byClass takes an IngressClass and gives back the controller its spec.controller names, nil when no platform's controller serves it
// a controller that serves only its own class names, like AGIC, doesn't serve an IngressClass of its controller under another name
func (m *Map) byClass(cls string, o map[string]any, skip func(*IngressReader) bool) *IngressServed {
	ctl, _ := str(o, "spec", "controller")
	matched := false
	for i := range m.Platforms {
		p := &m.Platforms[i]
		for j := range p.Translate.Ingress.Controllers {
			r := &p.Translate.Ingress.Controllers[j]
			if !r.serves(ctl) {
				continue
			}
			matched = true
			if skip(r) || (r.OnlyClasses && !slices.Contains(r.Classes, cls)) {
				continue
			}
			return &IngressServed{Platform: p.Distribution, Reader: r, Class: cls, Controller: ctl, ClassObject: o}
		}
	}
	// a controller a platform's markers own but no reader covers is that platform's, with no rule to read it by
	if owners := m.IngressControllerOwners(ctl); len(owners) > 0 && !matched {
		return &IngressServed{Platform: owners[0], Class: cls, Controller: ctl, ClassObject: o}
	}
	return nil
}

// byName takes an ingressClassName the export holds no IngressClass for and gives back the controller whose install creates that class, nil when none does
// an NginxIngressController's spec.ingressClassName is the IngressClass application routing creates for it, so one in the export names its class too
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/nginx_ingress_controller.go#L531-L565
func (m *Map) byName(cls string, f *IngressFacts, skip func(*IngressReader) bool) *IngressServed {
	_, nic := f.Nginx[cls]
	for i := range m.Platforms {
		p := &m.Platforms[i]
		for j := range p.Translate.Ingress.Controllers {
			r := &p.Translate.Ingress.Controllers[j]
			if skip(r) || r.Controller == "" {
				continue
			}
			if slices.Contains(r.Classes, cls) || (r.Reads == ReadsAppRouting && nic) {
				return &IngressServed{Platform: p.Distribution, Reader: r, Class: cls, Controller: r.Controller}
			}
		}
	}
	return nil
}

// byAnnotation takes a kubernetes.io/ingress.class value and gives back the controller that serves it, nil when none does
// application routing's NGINX also serves its NginxIngressController's class name by the annotation, it runs with --ingress-class set to it
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/manifests/nginx.go#L446-L449
func (m *Map) byAnnotation(v string, f *IngressFacts) *IngressServed {
	for i := range m.Platforms {
		p := &m.Platforms[i]
		for j := range p.Translate.Ingress.Controllers {
			r := &p.Translate.Ingress.Controllers[j]
			_, nic := f.Nginx[v]
			if slices.Contains(r.Annotations, v) || (r.Reads == ReadsAppRouting && nic) {
				return &IngressServed{Platform: p.Distribution, Reader: r, Class: v, Controller: r.Controller}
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

// IngressReading is an Ingress's exposure on its source as its controller builds it
type IngressReading struct {
	// Exposure is internal or external, empty when it can't be read for certain
	Exposure string
	// By says what it went by
	By string
	// Why says why it can't be read, for the decision, one reason per cause
	Why []string
	// Shown says the export shows the cause, like conflicting schemes, so the source builds no load balancer at all, rather than a setting it can't show
	Shown bool
	// Key is the decision it's asked by, ingress-group/<group> for an IngressGroup, ingress-group/<controller>/<group> for one whose controller takes groups only from params, else ingress-class/<class>
	Key string
	// Subject names what the decision is for, like IngressGroup shop, empty for a class
	Subject string
	// Basis are the objects it went by, for the decision's fingerprint
	Basis []any
}

// ReadIngressExposure takes the controller serving an Ingress, the Ingress and the export's facts, and reads its exposure
// internal is read whenever the rules allow nothing more public, external only when they say so for certain, else its empty with why
func (m *Map) ReadIngressExposure(s *IngressServed, ing map[string]any, f *IngressFacts) IngressReading {
	if f == nil {
		f = &IngressFacts{}
	}
	key := s.Class
	if key == "" {
		key = "(no class)"
	}
	r := IngressReading{By: s.By, Key: IngressClassFeature + key, Basis: []any{key, s.ClassObject}}
	ask := func(why string) IngressReading {
		r.Why = append(r.Why, why)
		return r
	}
	switch {
	case s.Unsure != "":
		return ask(s.Unsure)
	case s.Reader == nil:
		return ask(fmt.Sprintf("Its controller %s is %s's, and SetDrift has no rule for how it decides exposure", s.Controller, m.name(s.Platform)))
	}
	switch s.Reader.Reads {
	case ReadsLBC:
		return m.lbcExposure(s, ing, f)
	case ReadsAGIC:
		return agicExposure(r, ing)
	case ReadsAppRouting:
		return appRoutingExposure(r, s, f)
	case ReadsClass:
		if flag, ok := s.Reader.Flagged[s.Class]; ok {
			return ask(fmt.Sprintf("Its controller serves class %s only when its %s flag is on, which the export doesn't show", s.Class, flag))
		}
		switch {
		case s.Class == "" && s.Reader.Classless != "":
			r.Exposure = s.Reader.Classless
		case slices.Contains(s.Reader.InternalClasses, s.Class):
			r.Exposure = "internal"
		case slices.Contains(s.Reader.ExternalClasses, s.Class):
			r.Exposure = "external"
		default:
			return ask("Its class " + s.Class + " is one whose exposure SetDrift doesn't know")
		}
		return r
	}
	return ask("Its controller's rule " + s.Reader.Reads + " isn't one SetDrift reads")
}

// lbcScheme is one IngressGroup member's explicit scheme, known says the export shows where it comes from
// set says a scheme is written, an empty one too, which the controller refuses as an unknown scheme
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167
type lbcScheme struct {
	scheme, by string
	known, set bool
}

// lbcExposure reads an Ingress's scheme as the AWS Load Balancer Controller builds it, for its whole IngressGroup
// a member's IngressClassParams.spec.scheme comes before its scheme annotation, and the explicit schemes of every member must agree, else no load balancer is built
// params the export doesn't show may set the scheme over anything an Ingress says, so a member with such params makes the group a decision
// with no scheme set its the controller's --default-load-balancer-scheme, read from its Deployment, Auto Mode has no such flag
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_load_balancer.go#L138-L167
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L268-L291
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/config/controller_config.go#L193-L194
func (m *Map) lbcExposure(s *IngressServed, ing map[string]any, f *IngressFacts) IngressReading {
	group, _ := m.lbcGroup(s, ing, f)
	where := "Ingress " + objectRef(ing)
	key := IngressGroupFeature + objectRef(ing)
	if group != "" {
		where, key = "IngressGroup "+group, IngressGroupFeature+group
		// a group of Auto Mode's is apart from the Load Balancer Controller's of the same name, so it gets its own decision, keyed by its controller
		if s.Reader.ParamsGroupOnly {
			where, key = "IngressGroup "+group+" of "+s.Reader.Controller, IngressGroupFeature+s.Reader.Controller+"/"+group
		}
	}
	// invoking groupMembers for the group's Ingresses, its defined below
	members := m.groupMembers(s, ing, f, group)
	r := IngressReading{Key: key, Subject: where}
	// params that set a group name the controller rejects, an empty one too, build nothing for the Ingress, the CRD itself takes any name
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L271-L278
	if p, known, _ := m.lbcParams(s, f); known && p != nil && mapAt(p, "spec", "group") != nil {
		if g, _ := str(p, "spec", "group", "name"); !validGroupName(g) {
			name, _ := str(p, "metadata", "name")
			r.By, r.Basis = "IngressClassParams "+name+" group.name: "+strconv.Quote(g), []any{ing, s.ClassObject, p}
			bad := fmt.Sprintf("In %s, the IngressClassParams %s set the invalid group.name %q", where, name, g)
			// Auto Mode's docs don't say how it takes a group name, so it isn't taken as refused, nor as a group
			// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#ingress-reference read 2026-12-29
			if s.Reader.ParamsGroupOnly {
				r.Why = []string{bad + ", which the AWS Load Balancer Controller rejects, and EKS Auto Mode's docs don't say whether it does too"}
				return r
			}
			r.Why, r.Shown = []string{bad + ", which the AWS Load Balancer Controller rejects, so it builds no load balancer for it on the source"}, true
			return r
		}
	}
	// a group.name the controller rejects as an invalid IngressGroup, an empty one too, so it builds nothing for the Ingress, Auto Mode doesn't read the annotation
	// params that set a group come first, and the annotation is then never read, so with params the export doesn't show it isn't certain
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L271-L284
	if g, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/group.name"); group == "" && ok && !validGroupName(g) && !s.Reader.ParamsGroupOnly {
		params, known, why := m.lbcParams(s, f)
		r.By, r.Basis = "alb.ingress.kubernetes.io/group.name: "+strconv.Quote(g), []any{ing, s.ClassObject, params}
		bad := fmt.Sprintf("%s has an invalid alb.ingress.kubernetes.io/group.name %q, which the AWS Load Balancer Controller rejects", where, g)
		if !known {
			r.Why = []string{bad + ", so it builds no load balancer for it on the source unless its class's IngressClassParams set a group", "In " + where + ", " + why}
			return r
		}
		r.Why, r.Shown = []string{bad + ", so it builds no load balancer for it on the source"}, true
		return r
	}
	var explicit []lbcScheme
	var unknown []string
	for _, o := range members {
		ms := s
		if !sameObject(o, ing) {
			ms = m.IngressServedBy(o, "", f)
		}
		params, _, _ := m.lbcParams(ms, f)
		r.Basis = append(r.Basis, o, ms.ClassObject, params)
		sc := m.lbcMemberScheme(ms, o, f, group != "")
		if !sc.known {
			_, _, why := m.lbcParams(ms, f)
			if !slices.Contains(unknown, why) {
				unknown = append(unknown, why)
			}
		}
		if sc.set {
			explicit = append(explicit, sc)
		}
	}
	// only schemes the export shows for certain count toward a conflict or a refused scheme, a member with unseen params may have another
	schemes := map[string]bool{}
	var by []string
	var sure []lbcScheme
	for _, e := range explicit {
		by = append(by, e.by)
		if e.known {
			schemes[e.scheme] = true
			sure = append(sure, e)
		}
	}
	slices.Sort(by)
	by = slices.Compact(by)
	r.By = strings.Join(by, ", ")
	switch {
	case len(schemes) > 1:
		r.Why, r.Shown = []string{fmt.Sprintf("The schemes in %s conflict (%s), so the AWS Load Balancer Controller builds no load balancer for it on the source", where, r.By)}, true
		return r
	case len(schemes) == 1 && sure[0].scheme != "internal" && sure[0].scheme != "internet-facing":
		r.Why, r.Shown = []string{fmt.Sprintf("%s has the scheme %q, which the AWS Load Balancer Controller refuses, so it builds no load balancer for it on the source", where, sure[0].scheme)}, true
		return r
	case len(unknown) > 0:
		// each member whose params the export doesn't show is its own reason
		for _, u := range unknown {
			r.Why = append(r.Why, fmt.Sprintf("In %s, %s", where, u))
		}
		if r.By == "" {
			r.By = "no scheme the export shows"
		}
		return r
	case len(schemes) == 1:
		r.Exposure = map[string]string{"internal": "internal", "internet-facing": "external"}[sure[0].scheme]
		return r
	}
	scheme := f.LBCScheme
	if s.Reader.ParamsGroupOnly {
		scheme = ""
	}
	switch scheme {
	case "internet-facing":
		r.Exposure, r.By = "external", "no scheme set, the AWS Load Balancer Controller's --default-load-balancer-scheme, internet-facing"
	case SchemeUnread:
		r.By = "no scheme set, the AWS Load Balancer Controller's default"
		r.Why = []string{fmt.Sprintf("%s sets no scheme, so the AWS Load Balancer Controller builds it by its --default-load-balancer-scheme, which the export doesn't show", where)}
	default:
		r.Exposure, r.By = "internal", "no scheme set, the AWS Load Balancer Controller's default (its --default-load-balancer-scheme flag isn't in an export, taken as internal)"
		if f.LBCScheme != "" && !s.Reader.ParamsGroupOnly {
			r.By = "no scheme set, the AWS Load Balancer Controller's default, internal"
		}
	}
	return r
}

// groupMembers gives back the Ingresses of an IngressGroup of the controller serving an Ingress, sorted, the Ingress alone for no group
func (m *Map) groupMembers(s *IngressServed, ing map[string]any, f *IngressFacts, group string) []map[string]any {
	if group == "" {
		return []map[string]any{ing}
	}
	var members []map[string]any
	for _, o := range f.Ingresses {
		ms := m.IngressServedBy(o, "", f)
		// only the same controller's Ingresses share a group, the LBC's and Auto Mode's are apart
		if ms == nil || ms.Reader == nil || ms.Reader.Reads != ReadsLBC || ms.Reader.Controller != s.Reader.Controller {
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
	slices.SortFunc(members, func(a, b map[string]any) int { return strings.Compare(objectRef(a), objectRef(b)) })
	return members
}

// IngressGroupMembers takes the controller serving an Ingress, the Ingress and the facts, and gives back the other Ingresses sharing its load balancer, an AWS Load Balancer Controller IngressGroup's, none for another controller
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L232-L284
func (m *Map) IngressGroupMembers(s *IngressServed, ing map[string]any, f *IngressFacts) []map[string]any {
	if s == nil || s.Reader == nil || s.Reader.Reads != ReadsLBC || f == nil {
		return nil
	}
	group, _ := m.lbcGroup(s, ing, f)
	var out []map[string]any
	for _, o := range m.groupMembers(s, ing, f, group) {
		if !sameObject(o, ing) {
			out = append(out, o)
		}
	}
	return out
}

// IngressGroupOf takes the controller serving an Ingress, the Ingress and the facts, and gives back its explicit AWS Load Balancer Controller IngressGroup, empty for none or another controller
func (m *Map) IngressGroupOf(s *IngressServed, ing map[string]any, f *IngressFacts) string {
	if s == nil || s.Reader == nil || s.Reader.Reads != ReadsLBC || f == nil {
		return ""
	}
	g, _ := m.lbcGroup(s, ing, f)
	return g
}

// IngressParams takes the controller serving an Ingress and the facts, and gives back the IngressClassParams its class loads, nil for none, whether the export shows that, and why not
// a controller that reads no params has none, for certain
func (m *Map) IngressParams(s *IngressServed, f *IngressFacts) (map[string]any, bool, string) {
	if s == nil || s.Reader == nil || s.Reader.Reads != ReadsLBC || f == nil {
		return nil, true, ""
	}
	return m.lbcParams(s, f)
}

// lbcMemberScheme reads one IngressGroup member's explicit scheme, its IngressClassParams' first
// in a group the member's namespace/name leads what it went by
func (m *Map) lbcMemberScheme(s *IngressServed, ing map[string]any, f *IngressFacts, inGroup bool) lbcScheme {
	ref := ""
	if inGroup {
		ref = objectRef(ing) + " "
	}
	params, known, why := m.lbcParams(s, f)
	// params the export doesn't show may set the scheme over the annotation, so the annotation counts but isn't certain
	if !known {
		v, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/scheme")
		by := why
		if ok {
			by = ref + "alb.ingress.kubernetes.io/scheme: " + shownValue(v)
		}
		return lbcScheme{scheme: v, by: by, set: ok}
	}
	if params != nil {
		if v, ok := str(params, "spec", "scheme"); ok && v != "" {
			name, _ := str(params, "metadata", "name")
			return lbcScheme{scheme: v, by: "IngressClassParams " + name + " scheme: " + v, known: true, set: true}
		}
	}
	if v, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/scheme"); ok {
		return lbcScheme{scheme: v, by: ref + "alb.ingress.kubernetes.io/scheme: " + shownValue(v), known: true, set: true}
	}
	return lbcScheme{known: true}
}

// shownValue gives back an annotation's value as a message shows it, an empty one as ""
func shownValue(v string) string {
	if v == "" {
		return strconv.Quote(v)
	}
	return v
}

// lbcParams gives back the IngressClassParams an LBC class loads, nil when it loads none, and whether the export shows that, with why not
func (m *Map) lbcParams(s *IngressServed, f *IngressFacts) (map[string]any, bool, string) {
	// a class named by annotation loads no IngressClass, so no params
	if s == nil || s.ByAnnotation {
		return nil, true, ""
	}
	// the chart's alb class names no params unless they're given a spec, which is empty by default
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/helm/aws-load-balancer-controller/templates/ingressclass.yaml
	// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/helm/aws-load-balancer-controller/values.yaml#L154-L182
	if s.ClassObject == nil && (f.NoClasses || f.Brought != "" && s.Class == f.Brought) {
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
		return nil, false, "the IngressClassParams " + name + " of class " + s.Class + " isn't in the export, and its scheme comes before any Ingress's"
	}
	return p, true, ""
}

// lbcGroup gives back an Ingress's explicit IngressGroup, empty for its own implicit one, with its namespace/name
func (m *Map) lbcGroup(s *IngressServed, ing map[string]any, f *IngressFacts) (string, string) {
	if p, known, _ := m.lbcParams(s, f); known && p != nil && mapAt(p, "spec", "group") != nil {
		// params that set a group come before the annotation, an invalid name among them builds nothing, which lbcExposure reads
		if g, _ := str(p, "spec", "group", "name"); validGroupName(g) {
			return g, "Ingress " + objectRef(ing)
		}
		return "", "Ingress " + objectRef(ing)
	}
	// EKS Auto Mode doesn't read the group.name annotation, its groups come from IngressClassParams only
	// https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-alb.html#_ingress_annotations read 2026-12-29
	if s != nil && s.Reader != nil && s.Reader.ParamsGroupOnly {
		return "", "Ingress " + objectRef(ing)
	}
	if g, ok := str(ing, "metadata", "annotations", "alb.ingress.kubernetes.io/group.name"); ok && validGroupName(g) {
		return g, "Ingress " + objectRef(ing)
	}
	return "", "Ingress " + objectRef(ing)
}

// groupNamePattern is the IngressGroup names the AWS Load Balancer Controller takes, at most 63 characters
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L31
var groupNamePattern = regexp.MustCompile(`^([a-z0-9][-a-z0-9.]*)?[a-z0-9]$`)

// validGroupName tells if the AWS Load Balancer Controller takes an IngressGroup name, an empty one is refused too
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L354-L362
func validGroupName(g string) bool {
	return len(g) <= 63 && groupNamePattern.MatchString(g)
}

// agicExposure reads an Ingress's exposure as the Application Gateway Ingress Controller builds it
// use-private-ip is read with strconv.ParseBool, so True, 1 and t are private too, and its ORed with the controller-wide USE_PRIVATE_IP, which no Ingress shows
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/annotations/ingress_annotations.go#L250-L253
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/annotations/ingress_annotations.go#L327-L339
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/appgw/ingress_rules.go#L74-L76
// https://github.com/Azure/application-gateway-kubernetes-ingress/blob/1.9.18/pkg/environment/environment.go#L212
func agicExposure(r IngressReading, ing map[string]any) IngressReading {
	const k = "appgw.ingress.kubernetes.io/use-private-ip"
	v, set := str(ing, "metadata", "annotations", k)
	if b, err := strconv.ParseBool(v); set && err == nil && b {
		r.Exposure, r.By = "internal", k+": "+v
		return r
	}
	if set {
		r.By = k + ": " + v
	}
	r.Why = append(r.Why, "The Application Gateway Ingress Controller makes it private when its controller-wide USE_PRIVATE_IP (the Helm value appgw.usePrivateIP) is true, and the export doesn't show that setting")
	return r
}

// appRoutingExposure reads an Ingress's exposure from the NginxIngressController that serves its class, as AKS application routing builds it
// its Service takes the controller's loadBalancerAnnotations, and Azure's cloud provider makes it internal only for azure-load-balancer-internal exactly "true", and public for false or none
// any other value is a decision, as on a Service: True gets a public frontend its security group lets no Internet client reach, and a typo like ture a reachable one
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L31-L35
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/accesscontrol.go#L180-L202
// the default controller's annotations follow the cluster's default controller type, which the add-on writes onto it
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/default.go#L93-L102
// https://github.com/Azure/aks-app-routing-operator/blob/v0.2.27/pkg/controller/nginxingress/nginx_ingress_controller.go#L526-L566
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/azure_loadbalancer.go#L4327-L4333
// https://learn.microsoft.com/azure/aks/app-routing-nginx-configuration#control-the-default-nginx-ingress-controller-configuration read 2026-12-29
func appRoutingExposure(r IngressReading, s *IngressServed, f *IngressFacts) IngressReading {
	const k = "service.beta.kubernetes.io/azure-load-balancer-internal"
	nic, ok := f.Nginx[s.Class]
	if !ok {
		r.Why = append(r.Why, "The NginxIngressController serving class "+s.Class+" isn't in the export, and its loadBalancerAnnotations, or the cluster's default controller type (--app-routing-default-nginx-controller), decide whether it's internal")
		return r
	}
	r.Basis = append(r.Basis, nic)
	name, _ := str(nic, "metadata", "name")
	v, set := str(nic, "spec", "loadBalancerAnnotations", k)
	switch {
	case set && v == "true":
		r.Exposure, r.By = "internal", "NginxIngressController "+name+" "+k+": true"
		return r
	case !set || v == "false":
		r.Exposure, r.By = "external", "NginxIngressController "+name+", whose load balancer isn't internal"
		return r
	}
	r.By = "NginxIngressController " + name + " " + k + ": " + strconv.Quote(v)
	r.Why = append(r.Why, fmt.Sprintf("The NginxIngressController %s sets %s to %q in its loadBalancerAnnotations, and Azure's cloud provider is internal only for true and public only for false or none, as written, so SetDrift won't guess its exposure", name, k, v))
	return r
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
