// reads what a source's own controllers prove about a Service's, Ingress's or Gateway's exposure, the one place a translation takes the source's exposure from
// a key or class of another cloud's is one the source's controller ignored, so it never proves internal or public

package capability

import (
	"maps"
	"slices"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// the proofs ExposureProof gives back besides internal and external, none for an object that builds no load balancer on the source, unknown for one the source's own controllers don't prove either way
const (
	ProofNone    = "none"
	ProofUnknown = ""
)

// ExposureProof takes a Service, Ingress or Gateway as the export holds it and gives back what the source's own controllers prove it builds there, internal, external, ProofNone or ProofUnknown, with what it went by
// only keys and classes the source's own controllers honor count, ForeignExposureKeys and IngressHonored drop the rest before reading, by fix-lb-translate-gaps' SourceIgnoredKeys and SourceIgnoredIngressKeys, and with no source platform nothing is proof
// comps are the source's components, f what an Ingress's controller reads on the source
func (m *Map) ExposureProof(obj map[string]any, from platform.Distribution, comps Components, f *IngressFacts) (string, string) {
	kind, _ := str(obj, "kind")
	src := m.For(from)
	switch kind {
	case "Service":
		typ, _ := str(obj, "spec", "type")
		cls, _ := str(obj, "spec", "loadBalancerClass")
		if typ != "LoadBalancer" && cls == "" {
			return ProofNone, "type " + typ + ", no load balancer"
		}
		if src == nil {
			return ProofUnknown, "no source platform, so no key on it is known to be read"
		}
		ann := stringMap(mapAt(obj, "metadata", "annotations"))
		for _, k := range m.ForeignExposureKeys(cls, ann, from) {
			delete(ann, k)
		}
		x, by, _ := m.SourceExposure(cls, ann, from, comps)
		return x, by
	case "Gateway":
		cls, _ := str(obj, "spec", "gatewayClassName")
		if src == nil {
			return ProofUnknown, "Gateway class " + cls + ", with no source platform to say whose it is"
		}
		if x := m.GatewayExposure(cls, from); x != "" {
			return x, "Gateway class " + cls + ", " + src.Name + "'s"
		}
		if slices.ContainsFunc(m.Platforms, func(pl Platform) bool { return m.GatewayExposure(cls, pl.Distribution) != "" }) {
			return ProofNone, "Gateway class " + cls + ", another platform's, which builds nothing on " + src.Name
		}
		return ProofUnknown, "Gateway class " + cls + ", whose exposure SetDrift doesn't know"
	case "Ingress":
		if src == nil {
			return ProofUnknown, "no source platform, so no class or key on it is known to be read"
		}
		ing := m.IngressHonored(obj, from)
		s := m.IngressServedBy(ing, from, f)
		switch {
		case s == nil:
			return ProofUnknown, "class " + ingressClassName(ing) + ", which none of " + src.Name + "'s own controllers SetDrift knows is shown to serve"
		case s.Platform != from:
			return ProofUnknown, s.By + ", another cloud's controller, which " + src.Name + " doesn't run"
		case s.Unsure != "":
			return ProofUnknown, s.By + ". " + s.Unsure
		}
		// invoking IngressExposure, which reads the add-on its controller runs as and that controller's own rules, its defined in readers.go
		x, by := m.IngressExposure(ing, from, f)
		if x == "internal" && m.IngressAddon(s, from, f) == AddonOff {
			return ProofNone, by
		}
		return x, by
	}
	return ProofUnknown, kind + ", which SetDrift doesn't read an exposure for"
}

// GeneratedProof takes the load balancer keys a controller may copy from an object onto a Service it makes, like a self-managed Gateway's, and gives back what the source's own controllers prove that Service builds, with what it went by
// only the source's own keys prove it, another cloud's are dropped first, and with none left the cloud's default for a new Service is no proof, the controller may not make one, or may set keys of its own
func (m *Map) GeneratedProof(ann map[string]string, from platform.Distribution, comps Components) (string, string) {
	src := m.For(from)
	if src == nil {
		return ProofUnknown, "no source platform, so no key on it is known to be read"
	}
	own := maps.Clone(ann)
	for _, k := range m.ForeignExposureKeys("", own, from) {
		delete(own, k)
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(own)), m.ReadsExposure) {
		return ProofUnknown, "no load balancer key " + src.Name + "'s own controllers read, so only " + src.Name + "'s default for a new Service, which proves nothing"
	}
	// invoking GeneratedExposure for the source's rules for a Service with those keys, its defined in readers.go
	x, by, _ := m.GeneratedExposure(own, from, comps)
	return x, by
}

// IngressHonored gives back a copy of an Ingress without the annotations only other clouds' controllers read, SourceIgnoredIngressKeys, the ones the source's controller ignored
// an annotation no cloud owns, like kubernetes.io/ingress.class, stays
func (m *Map) IngressHonored(ing map[string]any, from platform.Distribution) map[string]any {
	out := maps.Clone(ing)
	ann := maps.Clone(mapAt(ing, "metadata", "annotations"))
	if ann == nil {
		return out
	}
	// invoking SourceIgnoredIngressKeys, its defined in lbkeys.go
	for _, k := range m.SourceIgnoredIngressKeys(stringMap(ann), from) {
		delete(ann, k)
	}
	md := maps.Clone(mapAt(ing, "metadata"))
	md["annotations"] = ann
	out["metadata"] = md
	return out
}

// stringMap copies a map's string values
func stringMap(m map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

// ingressClassName names an Ingress's class for people, by annotation first, (none) for one naming none
func ingressClassName(ing map[string]any) string {
	if v, ok := str(ing, "metadata", "annotations", "kubernetes.io/ingress.class"); ok {
		return v
	}
	if v, ok := str(ing, "spec", "ingressClassName"); ok {
		return v
	}
	return "(none)"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
