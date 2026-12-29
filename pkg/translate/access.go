// carries over who a load balancer or Ingress lets in and whether it refuses plain HTTP, never dropping either as a setting
// a source range moves to the target's own range key, an access control the target has no key for, or one SetDrift doesn't know, is a decision whose default keeps it off the internet
// an HTTPS-only Ingress or Service is written HTTPS-only on the target, by the target's own keys, or asked about where the target can't do it

package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// the choices for the decisions here, besides internal, external and leave-out
const (
	// RangesOnly lets only a Service's source ranges reach its load balancer on AKS, keeping out the rest of the VNet, as EKS and GKE do
	RangesOnly = "ranges-only"
	// WithNetwork takes AKS's default, its VNet and peered VNets reach the load balancer beside the source ranges
	WithNetwork = "with-network"
	// AllowPlain serves plain HTTP on a target that can't refuse it, the source refused it
	AllowPlain = "allow-plain"
)

// sourceRangesKey is Kubernetes' own annotation for a Service's source ranges, which spec.loadBalancerSourceRanges wins over
// https://github.com/kubernetes/cloud-provider/blob/v0.36.8/service/helpers/helper.go#L61-L85
const sourceRangesKey = "service.beta.kubernetes.io/load-balancer-source-ranges"

// serviceAccessKey tells if a Service annotation is an access control of some platform's, or a load balancer annotation SetDrift knows nothing of, which serviceAccess handles rather than the dropped settings
func (t *translator) serviceAccessKey(k string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool {
		lb := &pl.Translate.LoadBalancer
		return capability.IsAccessKey(lb.Access, k) || lb.Unread(k)
	})
}

// serviceAccess takes a load balancer Service's patch, ref, object, annotations and exposure, and carries over who it lets in, giving back the exposure to write and whether its left out
// its source ranges, from spec.loadBalancerSourceRanges or else the annotation, with another platform's range keys, go in spec.loadBalancerSourceRanges, the field every target reads
// EKS Auto Mode reads only the field, https://docs.aws.amazon.com/eks/latest/userguide/auto-configure-nlb.html read 2026-12-29
// another platform's access control the target has no key for, or a load balancer key SetDrift doesn't know, is a decision, internal by default
func (t *translator) serviceAccess(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string, exp string) (string, bool) {
	spec, _, _ := unstructured.NestedStringSlice(o.Object, "spec", "loadBalancerSourceRanges")
	ranges := slices.Clone(spec)
	from := "spec.loadBalancerSourceRanges"
	// checking if the field is empty, if so the annotation is read, as cloud-provider-aws and GKE do
	// a source that unions them, AKS, lets in both
	// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L56-L91
	union := false
	if src := t.m.For(t.from); src != nil {
		union = src.Translate.LoadBalancer.UnionRanges
	}
	if v := strings.TrimSpace(ann[sourceRangesKey]); v != "" && (len(ranges) == 0 || union) {
		if len(ranges) == 0 {
			from = sourceRangesKey
		} else {
			from += ", " + sourceRangesKey
		}
		ranges = append(ranges, capability.SplitRanges(v)...)
	}
	var blocked []capability.AccessHit
	// going through each platform's access keys on the Service, another's range keys add to the ranges, cloud-provider-azure unions them
	// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/configuration.go#L58-L118
	// only the source's own keys narrowed anything there, another platform's are inert on it, an export from no known cloud counts every other platform's
	for _, pl := range t.m.Platforms {
		if !t.readOnSource(pl) {
			continue
		}
		for _, h := range capability.ReadAccess(pl.Translate.LoadBalancer.Access, ann) {
			if !t.foreign(t.m.ServiceAnnotationOwners(h.Key)) {
				continue
			}
			if h.IsRanges {
				ranges = append(ranges, h.Ranges...)
				from += ", " + h.Key
				continue
			}
			blocked = append(blocked, h)
		}
	}
	// a load balancer annotation of another platform's that SetDrift knows nothing of may narrow who connects, so it counts as one with no equivalent
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if t.foreign(t.m.ServiceAnnotationOwners(k)) && slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool { return t.readOnSource(pl) && pl.Translate.LoadBalancer.Unread(k) }) {
			blocked = append(blocked, capability.AccessHit{Key: k, What: "is a load balancer annotation SetDrift doesn't know, so it may narrow who can connect"})
		}
	}
	ranges = slices.Compact(slices.Sorted(slices.Values(ranges)))
	// a range that isn't a CIDR is copied nowhere and asked about, AKS reads it as denying all but the valid ones, the others refuse the list
	// within one cloud they're read the same way, so they stay as they are
	var invalid []string
	if t.from != t.to {
		ranges, invalid = capability.SplitValid(ranges)
	}
	if len(invalid) > 0 {
		blocked = append(blocked, invalidRanges(invalid))
	}
	// checking if the ranges differ from what the field holds, if so the field is written, and the annotation goes, the field wins over it everywhere
	if len(ranges) > 0 && !slices.Equal(ranges, slices.Sorted(slices.Values(spec))) {
		op := "add"
		if len(spec) > 0 {
			op = "replace"
		}
		vals := make([]any, len(ranges))
		for i, r := range ranges {
			vals[i] = r
		}
		p.Ops = append(p.Ops, Op{Op: op, Path: "/spec/loadBalancerSourceRanges", Value: vals})
		p.Why = append(p.Why, fmt.Sprintf("source ranges %s, from %s, written in spec.loadBalancerSourceRanges, the field %s reads", strings.Join(ranges, ", "), from, t.tgt.Name))
	}
	// with no valid range left the field goes, so the target's cloud isn't handed a list it refuses, the decision below keeps it internal
	if len(ranges) == 0 && len(invalid) > 0 && len(spec) > 0 {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/loadBalancerSourceRanges"})
	}
	if _, ok := ann[sourceRangesKey]; ok && (len(ranges) > 0 || len(invalid) > 0) {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(sourceRangesKey)})
	}
	// checking if the exposure waits for a decision, if so who it lets in is asked once it's known
	if exp == "" {
		return exp, false
	}
	// invoking rangesOnly for the target's own network, its defined below
	t.rangesOnly(p, ref, o, ann, ranges)
	if len(blocked) == 0 {
		return exp, false
	}
	return t.askAccess("service-access/"+qualified(o), p, ref, "load balancer", exp, blocked, o.Object)
}

// rangesOnly takes a Service's patch, ref, object, annotations and source ranges, and on a target whose source ranges still let its own network in, like AKS's VNet, asks whether to keep it out, as the source did
// the default keeps it out, the source's posture, an earlier translation's or the source's own annotation already written is left
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/accesscontrol.go#L219-L227
func (t *translator) rangesOnly(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string, ranges []string) {
	ro := t.tgt.Translate.LoadBalancer.RangesOnly
	if ro == nil || len(ranges) == 0 || t.from == t.to {
		return
	}
	if strings.EqualFold(ann[ro.Annotation], ro.Value) {
		return
	}
	what := fmt.Sprintf("%s lets in only %s on %s. %s. ranges-only writes %s: %q so only the ranges get in, as on %s; with-network lets the VNet in too", ref, strings.Join(ranges, ", "), t.sourceName(), ro.What, ro.Annotation, ro.Value, t.sourceName())
	if t.decide(Decision{Feature: "source-ranges/" + qualified(o), What: what, Options: []string{RangesOnly, WithNetwork}, Default: RangesOnly, Basis: Fingerprint(o.Object)}) != RangesOnly {
		return
	}
	if len(ann) == 0 && !hasAddedAnnotations(p) {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
	}
	p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(ro.Annotation), Value: ro.Value})
	p.Why = append(p.Why, fmt.Sprintf("annotation %s: %q added, so only the source ranges reach it, as decided", ro.Annotation, ro.Value))
}

// readOnSource tells if a platform's keys were read on the source, its own platform's, or every platform's but the target's for an export of a cluster on no known cloud
func (t *translator) readOnSource(pl capability.Platform) bool {
	if pl.Distribution == t.to {
		return false
	}
	return t.m.For(t.from) == nil || pl.Distribution == t.from
}

// sourceName gives back the source platform's name, or the source's for an export of a cluster on no known cloud
func (t *translator) sourceName() string {
	if src := t.m.For(t.from); src != nil {
		return src.Name
	}
	return "the source"
}

// askAccess asks what to do with a load balancer or Ingress whose access controls the target has no key for, giving back the exposure to write and whether its left out
// internal is the default, it keeps everything off the internet the source kept off it; external is offered only for one the source made public, never for an internal one
func (t *translator) askAccess(feature string, p *Patch, ref, kind, exp string, blocked []capability.AccessHit, basis any) (string, bool) {
	var said []string
	for _, h := range blocked {
		said = append(said, h.Key+" "+h.What)
	}
	opts := []string{Internal, External}
	what := fmt.Sprintf("%s's %s lets in only some clients on %s: %s. %s has no key for that. internal keeps it off the internet, so only the target's own network reaches it; external makes it public, so restrict who reaches it yourself first; leave-out leaves it out", ref, kind, t.sourceName(), strings.Join(said, "; "), t.tgt.Name)
	// checking if its internal on the source, if so it can't become public, internal keeps it inside the network
	if exp == Internal {
		opts = []string{Internal, LeaveOut}
		what = fmt.Sprintf("%s's internal %s lets in only some clients on %s: %s. %s has no key for that. internal keeps it internal, so every host in the target's network reaches it, restrict that yourself; leave-out leaves it out", ref, kind, t.sourceName(), strings.Join(said, "; "), t.tgt.Name)
	} else {
		opts = append(opts, LeaveOut)
	}
	switch t.decide(Decision{Feature: feature, What: what, Options: opts, Default: Internal, Basis: Fingerprint(basis)}) {
	case LeaveOut:
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
		return "", true
	case External:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is public on %s with nothing narrowing who connects, as decided. Restrict it by hand before you point clients at it", ref, t.tgt.Name))
		return External, false
	case Internal:
		if exp != Internal {
			p.Why = append(p.Why, fmt.Sprintf("internal, as decided, since %s has no key for who it let in", t.tgt.Name))
		}
		return Internal, false
	}
	return "", false
}

// serviceTLS takes a load balancer Service's patch, ref, object and annotations, and when another platform's load balancer terminated TLS on its every port and the target's can't, asks, giving back whether its left out
// a Service whose every port was TLS refused plain connections, and the target's load balancer would pass them through to the Pods
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/service/model_build_listener.go#L132-L146
func (t *translator) serviceTLS(p *Patch, ref string, o *unstructured.Unstructured, ann map[string]string) bool {
	if t.tgt.Translate.LoadBalancer.TLS != nil {
		return false
	}
	for _, pl := range t.m.Platforms {
		tls := pl.Translate.LoadBalancer.TLS
		if tls == nil || !t.readOnSource(pl) || strings.TrimSpace(ann[tls.Certificate]) == "" || !t.foreign(t.m.ServiceAnnotationOwners(tls.Certificate)) {
			continue
		}
		// invoking allTLS for whether every TCP port was TLS, its defined below
		if !allTLS(o, ann[tls.Ports]) {
			continue
		}
		what := fmt.Sprintf("%s's load balancer served only TLS on %s, with %s, so it refused plain connections. %s's load balancer can't terminate TLS, it passes connections to the Pods as they come. allow-plain serves it so, make the Pods serve TLS themselves first; leave-out leaves it out", ref, pl.Name, tls.Certificate, t.tgt.Name)
		if t.decide(Decision{Feature: "https-only/" + "Service/" + qualified(o), What: what, Options: []string{LeaveOut, AllowPlain}, Default: LeaveOut, Basis: Fingerprint(o.Object)}) == LeaveOut {
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
			return true
		}
		return false
	}
	return false
}

// allTLS takes a Service and its ssl-ports value, and tells if every TCP port is in it, unset or * is every port
func allTLS(o *unstructured.Unstructured, ports string) bool {
	ps := capability.SplitRanges(ports)
	if len(ps) == 0 || slices.Contains(ps, "*") {
		return true
	}
	list, _, _ := unstructured.NestedSlice(o.Object, "spec", "ports")
	for _, it := range list {
		m, _ := it.(map[string]any)
		if proto, _ := m["protocol"].(string); proto != "" && proto != "TCP" {
			continue
		}
		name, _ := m["name"].(string)
		port := fmt.Sprint(m["port"])
		if !slices.Contains(ps, name) && !slices.Contains(ps, port) {
			return false
		}
	}
	return true
}

// ingressAccess takes an Ingress's patch, ref, object, the controller serving it on the source and its exposure, and carries over who it lets in
// it gives back the exposure to write, the annotations the target's controller needs for it and whether its left out
// its source ranges go in the target's range key, anything else, or ranges on a target with none, is a decision
func (t *translator) ingressAccess(p *Patch, ref string, o *unstructured.Unstructured, s *capability.IngressServed, exp string) (string, map[string]string, bool) {
	if s == nil || s.Reader == nil {
		return exp, nil, false
	}
	r := s.Reader
	// invoking withBackendServices for the annotations the controller reads off the backend Services too, its defined below
	ann := t.withBackendServices(o, r.BackendServices)
	hits := capability.ReadAccess(r.Access, ann)
	// invoking paramsAccess and backendConfigAccess for what the controller reads off its params and the backends' BackendConfigs, theyre defined below
	hits = append(t.paramsAccess(s), hits...)
	hits = append(hits, t.backendConfigAccess(o, r.Access)...)
	var ranges []string
	var blocked []capability.AccessHit
	paramsRanges := false
	for _, h := range hits {
		switch {
		// the params' ranges win over the annotation's, the AWS Load Balancer Controller reads the annotation only when the params hold none
		// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_listener.go#L268-L276
		case h.IsRanges && strings.HasPrefix(h.Key, "params."):
			ranges, paramsRanges = h.Ranges, true
		case h.IsRanges && !paramsRanges:
			ranges = append(ranges, h.Ranges...)
		case h.IsRanges:
		default:
			blocked = append(blocked, h)
		}
	}
	// a range that isn't a CIDR fails the source's controller or cloud, so its copied nowhere, and asked about
	ranges, invalid := capability.SplitValid(ranges)
	if len(invalid) > 0 {
		blocked = append(blocked, invalidRanges(invalid))
	}
	add := map[string]string{}
	if len(ranges) > 0 {
		if k := t.tgt.Translate.Ingress.SourceRanges; k != "" {
			ranges = slices.Compact(slices.Sorted(slices.Values(ranges)))
			add[k] = strings.Join(ranges, ",")
		} else {
			blocked = append(blocked, capability.AccessHit{Key: "source ranges", What: strings.Join(ranges, ", ")})
		}
	}
	if len(blocked) == 0 {
		return exp, add, false
	}
	exp, gone := t.askAccess("ingress-access/"+qualified(o), p, ref, "Ingress", exp, blocked, o.Object)
	return exp, add, gone
}

// withBackendServices takes an Ingress and the prefix of the annotations its controller reads off its backend Services, and gives back its annotations with theirs merged in, a Service's winning
func (t *translator) withBackendServices(o *unstructured.Unstructured, prefix string) map[string]string {
	ann := maps.Clone(o.GetAnnotations())
	if ann == nil {
		ann = map[string]string{}
	}
	if prefix == "" {
		return ann
	}
	for _, svc := range t.backendServices(o) {
		for k, v := range svc.GetAnnotations() {
			if strings.HasPrefix(k, prefix) {
				ann[k] = v
			}
		}
	}
	return ann
}

// backendServices gives back the Services an Ingress's rules and default backend name, those the export holds, in order
func (t *translator) backendServices(o *unstructured.Unstructured) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, b := range ingressBackends(o) {
		if svc := t.services[o.GetNamespace()+"/"+b.service]; svc != nil && !slices.Contains(out, svc) {
			out = append(out, svc)
		}
	}
	return out
}

// backend is one Service port an Ingress sends to, by name or number
type backend struct {
	service, portName string
	port              int64
}

// ingressBackends gives back every backend an Ingress names, its default backend and each path's
func ingressBackends(o *unstructured.Unstructured) []backend {
	var out []backend
	read := func(m map[string]any) {
		name, _, _ := unstructured.NestedString(m, "service", "name")
		if name == "" {
			return
		}
		pn, _, _ := unstructured.NestedString(m, "service", "port", "name")
		num, _, _ := unstructured.NestedInt64(m, "service", "port", "number")
		out = append(out, backend{service: name, portName: pn, port: num})
	}
	if d, ok, _ := unstructured.NestedMap(o.Object, "spec", "defaultBackend"); ok {
		read(d)
	}
	rules, _, _ := unstructured.NestedSlice(o.Object, "spec", "rules")
	for _, rule := range rules {
		rm, _ := rule.(map[string]any)
		paths, _, _ := unstructured.NestedSlice(rm, "http", "paths")
		for _, pa := range paths {
			pm, _ := pa.(map[string]any)
			if b, ok := pm["backend"].(map[string]any); ok {
				read(b)
			}
		}
	}
	return out
}

// nodePortBackends tells if every backend an Ingress names, of none, is a Service the export holds with node ports, NodePort or LoadBalancer, which instance targets reach too
// a ClusterIP backend, or one the export doesn't hold, needs ip targets on the AWS Load Balancer Controller, which refuses it otherwise
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_target_group.go#L206-L210
func (t *translator) nodePortBackends(o *unstructured.Unstructured) bool {
	bs := ingressBackends(o)
	for _, b := range bs {
		svc := t.services[o.GetNamespace()+"/"+b.service]
		if svc == nil {
			return false
		}
		if typ, _, _ := unstructured.NestedString(svc.Object, "spec", "type"); typ != "NodePort" && typ != "LoadBalancer" {
			return false
		}
	}
	// an Ingress naming no backend has no targets to type
	return true
}

// paramsOf takes the controller serving an Ingress, and gives back the name and spec of the IngressClassParams its class loads, nil for none or one the export doesn't hold
func (t *translator) paramsOf(s *capability.IngressServed) (string, map[string]any) {
	if s == nil || s.ClassObject == nil {
		return "", nil
	}
	group, _, _ := unstructured.NestedString(s.ClassObject, "spec", "parameters", "apiGroup")
	name, _, _ := unstructured.NestedString(s.ClassObject, "spec", "parameters", "name")
	params := t.ingressFacts.Params[group+"/"+name]
	if params == nil {
		return "", nil
	}
	spec, _, _ := unstructured.NestedMap(params, "spec")
	return name, spec
}

// paramsAccess takes the controller serving an Ingress, and reads its IngressClassParams field by field, giving back their access controls, a field SetDrift doesn't model counting as one
// ReadParams is in pkg/capability/access.go
func (t *translator) paramsAccess(s *capability.IngressServed) []capability.AccessHit {
	name, spec := t.paramsOf(s)
	if spec == nil {
		return nil
	}
	return capability.ReadParams(s.Reader, name, spec).Access
}

// backendConfigAccess takes an Ingress and its controller's access keys, and reads those the BackendConfigs its backend Services name turn on, like GKE's Cloud Armor policy or Identity-Aware Proxy
// a Service names them in cloud.google.com/backend-config, or the older beta key, as JSON with a default and a config per port
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/annotations/service.go#L37-L47
func (t *translator) backendConfigAccess(o *unstructured.Unstructured, keys []capability.AccessKey) []capability.AccessHit {
	if !slices.ContainsFunc(keys, func(k capability.AccessKey) bool { return k.BackendConfig != "" }) {
		return nil
	}
	var out []capability.AccessHit
	seen := map[string]bool{}
	for _, svc := range t.backendServices(o) {
		ann := svc.GetAnnotations()
		v := ann["cloud.google.com/backend-config"]
		if v == "" {
			v = ann["beta.cloud.google.com/backend-config"]
		}
		var cfg struct {
			Default string            `json:"default"`
			Ports   map[string]string `json:"ports"`
		}
		if json.Unmarshal([]byte(v), &cfg) != nil {
			continue
		}
		names := append([]string{cfg.Default}, slices.Sorted(maps.Values(cfg.Ports))...)
		for _, n := range names {
			bc := t.backendConfigs[svc.GetNamespace()+"/"+n]
			if n == "" || bc == nil || seen[n] {
				continue
			}
			seen[n] = true
			for _, k := range keys {
				if k.BackendConfig == "" {
					continue
				}
				val, found, _ := unstructured.NestedFieldNoCopy(bc, append([]string{"spec"}, strings.Split(k.BackendConfig, ".")...)...)
				if !found || val == false || val == "" || val == nil {
					continue
				}
				out = append(out, capability.AccessHit{Key: "BackendConfig " + n + " " + k.BackendConfig, What: k.What})
			}
		}
	}
	return out
}

// invalidRanges gives back the access hit for source ranges that aren't CIDRs
// AKS reads one as denying everything but the valid ranges, the AWS Load Balancer Controller and the other cloud providers refuse the list
// https://github.com/kubernetes-sigs/cloud-provider-azure/blob/v1.37.7/pkg/provider/loadbalancer/accesscontrol.go#L219-L227
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_listener.go#L279-L285
func invalidRanges(invalid []string) capability.AccessHit {
	return capability.AccessHit{Key: "source ranges", What: fmt.Sprintf("hold %s, which aren't CIDRs, so the source refused the list or let in only the valid ranges. Only the valid ones are carried over", strings.Join(invalid, ", "))}
}

// ingressHTTPS takes an Ingress's patch, ref, object and the controller serving it on the source, and when it refused or redirected plain HTTP gives back the target's annotations that do the same, and whether its left out
// the source's listeners are read off its annotations, its IngressClassParams and the FrontendConfig it names together, as its controller does
// a target with no key for it asks, leave-out by default, since serving plain HTTP where the source refused it sends cookies and passwords in the clear
// something that may refuse it which SetDrift can't read, like a FrontendConfig the export doesn't hold, asks too, writing the target's HTTPS keys by default
func (t *translator) ingressHTTPS(p *Patch, ref string, o *unstructured.Unstructured, s *capability.IngressServed) (map[string]string, bool) {
	if s == nil || s.Reader == nil {
		return nil, false
	}
	_, params := t.paramsOf(s)
	rd := capability.ReadHTTPS(s.Reader.HTTPS, o.GetAnnotations(), params)
	// invoking frontendHTTPS for what the FrontendConfig it names says, its defined below
	if rd.Key == "" {
		rd = t.frontendHTTPS(ref, o, s.Reader.FrontendConfig)
	}
	if rd.Key == "" {
		return nil, false
	}
	tgt := t.tgt.Translate.Ingress
	write, how := tgt.HTTPSOnly, "refuses plain HTTP"
	if rd.Redirect && tgt.HTTPSRedirect != nil {
		write, how = tgt.HTTPSRedirect, "redirects plain HTTP to HTTPS"
	}
	feature := "https-only/" + "Ingress/" + qualified(o)
	if write == nil {
		what := fmt.Sprintf("%s refused plain HTTP on %s (%s). SetDrift knows no key that makes %s's Ingress refuse or redirect it. allow-plain serves it over plain HTTP too, so add a redirect yourself first; leave-out leaves it out", ref, t.sourceName(), rd.Key, t.tgt.Name)
		if rd.Unknown {
			what = fmt.Sprintf("%s may refuse plain HTTP on %s: %s. SetDrift knows no key that makes %s's Ingress refuse or redirect it. allow-plain serves it over plain HTTP too, so add a redirect yourself first; leave-out leaves it out", ref, t.sourceName(), rd.Key, t.tgt.Name)
		}
		if t.decide(Decision{Feature: feature, What: what, Options: []string{LeaveOut, AllowPlain}, Default: LeaveOut, Basis: Fingerprint(o.Object)}) == LeaveOut {
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
			return nil, true
		}
		return nil, false
	}
	if rd.Unknown {
		what := fmt.Sprintf("%s may refuse plain HTTP on %s: %s. equivalent makes it HTTPS only on %s (%s), the safe reading; allow-plain serves plain HTTP too", ref, t.sourceName(), rd.Key, t.tgt.Name, formatParams(write))
		if t.decide(Decision{Feature: feature, What: what, Options: []string{Equivalent, AllowPlain}, Default: Equivalent, Basis: Fingerprint(o.Object)}) != Equivalent {
			return nil, false
		}
	}
	if rd.Redirect && tgt.HTTPSRedirect == nil {
		how = "refuses plain HTTP, the source redirected it, and " + t.tgt.Name + " has no key for a redirect"
	}
	p.Why = append(p.Why, fmt.Sprintf("HTTPS only (%s on the source), so it %s on %s", rd.Key, how, t.tgt.Name))
	if tgt.HTTPSNeeds != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is HTTPS only on %s: %s", ref, t.tgt.Name, tgt.HTTPSNeeds))
	}
	return write, false
}

// frontendHTTPS takes an Ingress's ref and object and the FrontendConfig its controller reads, and tells if the one it names redirects plain HTTP
// one the export doesn't hold, or with a field SetDrift doesn't model, may, so the reading is unknown, its other settings go in a note
func (t *translator) frontendHTTPS(ref string, o *unstructured.Unstructured, fc *capability.FrontendConfig) capability.HTTPSReading {
	if fc == nil {
		return capability.HTTPSReading{}
	}
	name := strings.TrimSpace(o.GetAnnotations()[fc.Annotation])
	if name == "" {
		return capability.HTTPSReading{}
	}
	where := fmt.Sprintf("%s %s", fc.Kind, name)
	cfg := t.frontendConfigs[o.GetNamespace()+"/"+name]
	if cfg == nil {
		return capability.HTTPSReading{Key: fmt.Sprintf("it names %s in %s, which the export doesn't hold, and it can redirect plain HTTP to HTTPS", where, fc.Annotation), Unknown: true}
	}
	spec, _, _ := unstructured.NestedMap(cfg, "spec")
	path := strings.Split(fc.Redirect, ".")
	var unknown []string
	for _, f := range slices.Sorted(maps.Keys(spec)) {
		switch what, ok := fc.Settings[f]; {
		case f == path[0]:
		case ok:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its %s %s %s", ref, where, f, what))
		default:
			unknown = append(unknown, f)
		}
	}
	if on, _, _ := unstructured.NestedBool(spec, path...); on {
		return capability.HTTPSReading{Key: where + " " + fc.Redirect, Redirect: true}
	}
	if len(unknown) > 0 {
		return capability.HTTPSReading{Key: fmt.Sprintf("its %s sets %s, which SetDrift doesn't model", where, strings.Join(unknown, ", ")), Unknown: true}
	}
	return capability.HTTPSReading{}
}

// ingressBackend takes an Ingress and the controller serving it on the source, and gives back the target's annotations for the backends' protocol and health check path the source set, and the backend Services that speak HTTPS when only some do
// with every backend HTTPS the Ingress says so, with some the Services do, the AWS Load Balancer Controller reads the key off each and the Service's wins
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/model_build_target_group.go#L320
func (t *translator) ingressBackend(o *unstructured.Unstructured, s *capability.IngressServed) (map[string]string, []*unstructured.Unstructured) {
	tgt := t.tgt.Translate.Ingress
	if s == nil || s.Reader == nil {
		return nil, nil
	}
	r := s.Reader
	out := map[string]string{}
	if r.HealthCheckPath != "" && tgt.HealthCheckPath != "" {
		if v := o.GetAnnotations()[r.HealthCheckPath]; v != "" {
			out[tgt.HealthCheckPath] = v
		}
	}
	if r.BackendProtocol == nil || tgt.BackendProtocol == "" {
		return out, nil
	}
	if v := o.GetAnnotations()[r.BackendProtocol.Annotation]; r.BackendProtocol.Annotation != "" && strings.EqualFold(v, "https") {
		out[tgt.BackendProtocol] = tgt.HTTPSValue
		return out, nil
	}
	if len(r.BackendProtocol.ServicePorts) == 0 {
		return out, nil
	}
	var https []*unstructured.Unstructured
	all := true
	for _, b := range ingressBackends(o) {
		svc := t.services[o.GetNamespace()+"/"+b.service]
		if svc == nil {
			all = false
			continue
		}
		// invoking portProtocol for what the Service says its port speaks, its defined below
		if portProtocol(svc, b, r.BackendProtocol.ServicePorts) == "HTTPS" {
			if !slices.Contains(https, svc) {
				https = append(https, svc)
			}
		} else {
			all = false
		}
	}
	if len(https) > 0 && all {
		out[tgt.BackendProtocol] = tgt.HTTPSValue
		return out, nil
	}
	return out, https
}

// portProtocol takes a Service, an Ingress backend on it and the annotations holding its ports' protocols by port name, and gives back the protocol of that port, upper case, empty when none is set
// ingress-gce reads the older key first and keys the map by the port's name
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/annotations/service.go#L81-L104
func portProtocol(svc *unstructured.Unstructured, b backend, keys []string) string {
	name := b.portName
	if name == "" {
		ports, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
		for _, it := range ports {
			m, _ := it.(map[string]any)
			if fmt.Sprint(m["port"]) == strconv.FormatInt(b.port, 10) {
				name, _ = m["name"].(string)
			}
		}
	}
	for _, k := range keys {
		v, ok := svc.GetAnnotations()[k]
		if !ok {
			continue
		}
		var byPort map[string]string
		if json.Unmarshal([]byte(v), &byPort) != nil {
			return ""
		}
		return strings.ToUpper(byPort[name])
	}
	return ""
}

// httpsBackends writes the target's backend protocol on the backend Services that speak HTTPS where only some of an Ingress's backends do, once every object is through so their own patches are there
func (t *translator) httpsBackends() {
	tgt := t.tgt.Translate.Ingress
	for _, svc := range t.httpsSvc {
		p := &t.r.Patches[t.patchOf(svc)]
		if p.Delete || opAtPath(p, "/metadata/annotations/"+escape(tgt.BackendProtocol)) {
			continue
		}
		if len(svc.GetAnnotations()) == 0 && !hasAddedAnnotations(p) {
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
		}
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(tgt.BackendProtocol), Value: tgt.HTTPSValue})
		p.Why = append(p.Why, fmt.Sprintf("annotation %s: %s added: its port serves HTTPS on the source, and %s's ALB reads the protocol off the Service", tgt.BackendProtocol, tgt.HTTPSValue, t.tgt.Name))
	}
}

// ingressClassObjects writes the IngressClass and params the target variant's clusters don't come with, like Auto Mode's, once, when an Ingress was moved to its class
// a class of that name in the export, kept on the target, is the user's own and nothing is written
func (t *translator) ingressClassObjects(objs []*unstructured.Unstructured) {
	ic := t.variant
	if ic == nil || ic.IngressClass == nil || !t.ingressMoved {
		return
	}
	name := t.tgt.Translate.Ingress.ClassName
	for _, o := range objs {
		if o.GetKind() != "IngressClass" || o.GetName() != name {
			continue
		}
		if i := t.findPatch(o); i < 0 || !t.r.Patches[i].Delete {
			return
		}
	}
	w := ic.IngressClass
	cls := map[string]any{"controller": w.Controller}
	if w.ParamsKind != "" {
		group, _, _ := strings.Cut(w.ParamsAPIVersion, "/")
		cls["parameters"] = map[string]any{"apiGroup": group, "kind": w.ParamsKind, "name": name}
		t.r.Added = append(t.r.Added, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": w.ParamsAPIVersion, "kind": w.ParamsKind,
			"metadata": map[string]any{"name": name},
			"spec":     maps.Clone(w.Params),
		}})
	}
	t.r.Added = append(t.r.Added, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "IngressClass",
		"metadata": map[string]any{"name": name},
		"spec":     cls,
	}})
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s clusters come with no IngressClass, so the translation adds IngressClass %s (controller %s) and its %s, and the Ingresses moved to it are served. Leave them out if the cluster already has a class %s", t.tgt.Name, variantTitle(t.variant), name, w.Controller, w.ParamsKind, name))
}

// variantUnsupported takes an Ingress's patch, ref, object and the controller serving it, and in a translation within one cloud to a variant whose own controller doesn't read some of that controller's keys, like Auto Mode's, asks when it sets them
// on the target the Ingress keeps its class, which only the source's controller serves, and the variant's controller would lose those keys, so leave-out is the default
func (t *translator) variantUnsupported(p *Patch, ref string, o *unstructured.Unstructured, s *capability.IngressServed) {
	v := t.variant
	if s == nil || s.Reader == nil || v == nil || len(v.Unsupported) == 0 || v.IngressClass == nil || s.Reader.Controller == v.IngressClass.Controller {
		return
	}
	hits := capability.ReadAccess(v.Unsupported, t.withBackendServices(o, s.Reader.BackendServices))
	if name, spec := t.paramsOf(s); spec != nil {
		for _, u := range v.Unsupported {
			if u.Params == "" || !capability.ReadParamsSet(spec, u.Params, u.Open) {
				continue
			}
			hits = append(hits, capability.AccessHit{Key: "params." + u.Params, What: fmt.Sprintf("(IngressClassParams %s) %s", name, u.What)})
		}
	}
	if len(hits) == 0 {
		return
	}
	var said []string
	for _, h := range hits {
		said = append(said, h.Key+" "+h.What)
	}
	what := fmt.Sprintf("%s is served by %s on the source and sets what %s %s clusters' own controller (%s) doesn't read: %s. It keeps class %s, which only %s serves, so install that on the target or the settings are lost when you move it to %s's class. accept-unenforced keeps it as it is; leave-out leaves it out", ref, s.Reader.Controller, t.tgt.Name, variantTitle(v), v.IngressClass.Controller, strings.Join(said, "; "), s.Class, s.Reader.Controller, variantTitle(v))
	if t.decide(Decision{Feature: "ingress-access/" + qualified(o), What: what, Options: []string{LeaveOut, AcceptUnenforced}, Default: LeaveOut, Basis: Fingerprint(o.Object)}) == LeaveOut {
		p.Delete = true
		p.Why = append(p.Why, "left out, as decided: "+what)
	}
}

// frontendConfigKind tells if a group and kind are the FrontendConfig some platform's Ingress controller reads
func (t *translator) frontendConfigKind(group, kind string) bool {
	return slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool {
		return slices.ContainsFunc(pl.Translate.Ingress.Controllers, func(r capability.IngressReader) bool {
			return r.FrontendConfig != nil && r.FrontendConfig.Group == group && r.FrontendConfig.Kind == kind
		})
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
