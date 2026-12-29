// reads what a StorageClass, a Service or an Ingress is by the platforms' settings, a class's storage tier and a load balancer's exposure, which translate and diff both go by

package capability

import (
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// TierOf takes a StorageClass's provisioner and parameters and gives back the storage tier its disks are, with the platform's entry for it, empty when no platform's tier matches
func (m *Map) TierOf(prov string, params map[string]string) (string, *StorageTier) {
	// going through every platform's tiers, in the map's order
	for i := range m.Platforms {
		for j := range m.Platforms[i].Translate.Storage {
			st := &m.Platforms[i].Translate.Storage[j]
			if !slices.Contains(st.Provisioners, prov) {
				continue
			}
			// invoking Param to read the tier's parameter without regard to case, its defined below
			v, ok := Param(params, st.Parameter)
			switch {
			case st.Parameter == "":
				return st.Tier, st
			case ok && slices.ContainsFunc(st.Values, func(x string) bool { return strings.EqualFold(x, v) }):
				return st.Tier, st
			case !ok && st.Default:
				return st.Tier, st
			}
		}
	}
	return "", nil
}

// Param reads a StorageClass parameter without regard to case, Azure's skuName is also written skuname and storageaccounttype
func Param(params map[string]string, name string) (string, bool) {
	for k, v := range params {
		if strings.EqualFold(k, name) || (strings.EqualFold(name, "skuName") && strings.EqualFold(k, "storageaccounttype")) {
			return v, true
		}
	}
	return "", false
}

// ServiceExposure reads a load balancer Service's exposure, internal or external, from its class and annotations on the platform that owns them, else by the rules of platform from, and says what it went by
// the exposure is empty, a decision, when an exposure annotation has a value it doesn't know, two of them disagree, or nothing positively says public: an internal load balancer must never be guessed public
func (m *Map) ServiceExposure(cls string, ann map[string]string, from platform.Distribution) (exposure, source string) {
	src := m.For(from)
	var found, by []string
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		// going through the platform's exposure annotations, its current one first, then the older ones it still reads
		for _, k := range pl.Translate.LoadBalancer.ExposureKeys() {
			v, ok := ann[k.Annotation]
			if !ok {
				continue
			}
			x := k.read(v)
			// checking if another cloud's key reads external on a known source, if so its skipped, that cloud's controller never builds the source's load balancer, so it can't say its public
			if x == "external" && src != nil && pl.Distribution != src.Distribution {
				continue
			}
			by = append(by, k.Annotation+": "+v)
			found = append(found, x)
		}
	}
	// checking if any exposure annotation was found, if so they must all read the same
	if len(found) > 0 {
		slices.Sort(found)
		if found[0] == "" || found[0] != found[len(found)-1] {
			return "", strings.Join(by, ", ")
		}
		return found[0], strings.Join(by, ", ")
	}
	if cls != "" {
		for _, pl := range m.Platforms {
			if d, ok := pl.Translate.LoadBalancer.ClassDefaults[cls]; ok {
				return d, "the default of " + pl.Name + "'s class " + cls
			}
		}
		// checking if theres a platform to go by, if so a class none of the rules know is a decision, its controller's default can't be guessed
		if src != nil {
			return "", "load balancer class " + cls + ", which SetDrift doesn't know"
		}
	}
	// with no platform to go by, internal is the safe reading: a public load balancer is a choice to make, not to fall into
	if src == nil {
		return "internal", "no platform to go by, so the safe reading"
	}
	lb := &src.Translate.LoadBalancer
	def, went := lb.Default, src.Name+"'s default"
	// checking if a Service naming no class picks its provisioner by type, if so its that provisioner's default, and a type the rules don't know is a decision
	if t, v, ok := lb.TypeOf(ann); ok {
		if t == nil {
			return "", lb.Types.Annotation + ": " + v + ", a type SetDrift doesn't know"
		}
		def, went = t.Default, "the default of "+src.Name+"'s "+lb.Types.Annotation+": "+v
	}
	if def == "internal" {
		return def, went
	}
	// checking if the Service carries a key of the source's load balancer family the rules don't know, if so its a decision and never a public default
	// a setting known to leave the exposure alone, like a health check or cross-zone balancing, doesn't count, so only a spelling SetDrift has never seen stops the default
	if k := lb.UnknownKey(ann); k != "" {
		return "", k + ": " + ann[k] + ", a load balancer annotation SetDrift doesn't know"
	}
	if def == "" {
		return "internal", "no default on " + src.Name + ", so the safe reading"
	}
	return def, went
}

// ExposureKeys gives back the annotations the platform reads a load balancer's exposure from, its current one first, then the older ones
func (lb *LoadBalancer) ExposureKeys() []ExposureKey {
	return append([]ExposureKey{{Annotation: lb.Annotation, InternalValues: lb.InternalValues, ExternalValues: lb.ExternalValues}}, lb.Older...)
}

// IsExposureKey tells if an annotation is one the platform reads a load balancer's exposure from, its current one or an older one
func (lb *LoadBalancer) IsExposureKey(k string) bool {
	return slices.ContainsFunc(lb.ExposureKeys(), func(e ExposureKey) bool { return e.Annotation == k })
}

// read takes an exposure key's value and gives back internal, external, or empty when it isn't one the key knows
// a key the platform reads exactly matches its values as written, so False on the legacy AWS key is a decision, not external
func (k ExposureKey) read(v string) string {
	same := func(x string) bool { return strings.EqualFold(x, v) }
	if k.Exact {
		same = func(x string) bool { return x == v }
	}
	switch {
	case slices.ContainsFunc(k.InternalValues, same):
		return "internal"
	case slices.ContainsFunc(k.ExternalValues, same):
		return "external"
	}
	return ""
}

// TypeOf takes a Service's annotations and gives back the provisioner its type annotation picks with the value, nil when the value isn't one the platform knows, and whether the annotation is set
func (lb *LoadBalancer) TypeOf(ann map[string]string) (*ProvisionerType, string, bool) {
	if lb.Types == nil {
		return nil, "", false
	}
	v, ok := ann[lb.Types.Annotation]
	if !ok {
		return nil, "", false
	}
	// going through the values, matched as written
	for i := range lb.Types.Values {
		if lb.Types.Values[i].Value == v {
			return &lb.Types.Values[i], v, true
		}
	}
	return nil, v, true
}

// UnknownKey takes a Service's annotations and gives back the first, in order, of the platform's load balancer family that isn't an exposure key, its type or a known setting, empty when there's none
func (lb *LoadBalancer) UnknownKey(ann map[string]string) string {
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		// checking if the key is in the family, if not the platform's load balancer doesn't read it, InFamily is defined below
		if !lb.InFamily(k) {
			continue
		}
		if lb.IsExposureKey(k) || (lb.Types != nil && k == lb.Types.Annotation) || lb.isSetting(k) {
			continue
		}
		return k
	}
	return ""
}

// InFamily tells if an annotation is one of the platform's load balancer annotations
func (lb *LoadBalancer) InFamily(k string) bool {
	return slices.ContainsFunc(lb.Family, func(p string) bool { return strings.HasPrefix(k, p) })
}

// isSetting tells if a family annotation is one known to leave the exposure alone, by its key or a prefix ending in - or .
func (lb *LoadBalancer) isSetting(k string) bool {
	return slices.ContainsFunc(lb.Settings, func(s string) bool {
		if strings.HasSuffix(s, "-") || strings.HasSuffix(s, ".") {
			return strings.HasPrefix(k, s)
		}
		return k == s
	})
}

// ServiceController takes a Service naming no class and gives back the feature table's row for the controller its type annotation hands it to on platform d, empty when its none
func (m *Map) ServiceController(ann map[string]string, d platform.Distribution) string {
	p := m.For(d)
	if p == nil {
		return ""
	}
	if t, _, _ := p.Translate.LoadBalancer.TypeOf(ann); t != nil {
		return t.Controller
	}
	return ""
}

// IngressExposure takes an Ingress's class and annotations and reads its exposure on the platform its class belongs to, and says what it went by
func (m *Map) IngressExposure(cls string, ann map[string]string) (exposure, source string) {
	// going through every platform, by its exposure annotation and then its classes
	for _, pl := range m.Platforms {
		ing := pl.Translate.Ingress
		// checking if the Ingress has this platform's exposure annotation
		if v, ok := ann[ing.ExposureAnnotation]; ok && ing.ExposureAnnotation != "" {
			// checking if its value means internal or external
			switch {
			case slices.Contains(ing.InternalValues, v):
				return "internal", ing.ExposureAnnotation + ": " + v
			case slices.Contains(ing.ExternalValues, v):
				return "external", ing.ExposureAnnotation + ": " + v
			}
		}
		// checking if the class is this platform's internal class
		if ing.InternalClass != "" && cls == ing.InternalClass {
			return "internal", "class " + cls
		}
		// checking if the class is this platform's external class
		if ing.ExternalClass != "" && cls == ing.ExternalClass {
			return "external", "class " + cls
		}
	}
	// then going by the default of the platforms that own the class
	for _, d := range m.IngressClassOwners(cls) {
		// checking if this platform has a default exposure
		if p := m.For(d); p != nil && p.Translate.Ingress.Default != "" {
			return p.Translate.Ingress.Default, "the default of " + p.Name + "'s class " + cls
		}
	}
	// with no platform to go by, internal is the safe reading
	return "internal", "no platform to go by, so the safe reading"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
