// reads what a StorageClass, a Service or an Ingress is by the platforms' settings, a class's storage tier and a load balancer's exposure, which translate and diff both go by

package capability

import (
	"fmt"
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

// Components is what a reading knows of the source cluster's components, Known false when it knows nothing, like a manifest directory with no snapshot, else Names are the ones its profile lists
type Components struct {
	Known bool
	Names []string
}

// ServiceExposure reads a live load balancer Service's exposure, invoking SourceExposure, its defined below, with the components taken as known and none of them a class mutator
// a live Service already carries the class a mutating webhook gave it, so no webhook is left to change it
func (m *Map) ServiceExposure(cls string, ann map[string]string, from platform.Distribution) (exposure, source string) {
	x, by, _ := m.SourceExposure(cls, ann, from, Components{Known: true})
	return x, by
}

// SourceExposure reads a load balancer Service's exposure, internal or external, from its class and annotations on the platform that owns them, else by the rules of platform from, and says what it went by
// the exposure is empty, a decision, when an exposure annotation has a value it doesn't know, two of them disagree, or nothing positively says public: an internal load balancer must never be guessed public
// why is then the reason, a sentence for people, empty when theres an exposure
// comps are the source's components, a Service that would take the public default is a decision when a class mutator, like the AWS Load Balancer Controller's webhook, may give it an internal class on the target
func (m *Map) SourceExposure(cls string, ann map[string]string, from platform.Distribution, comps Components) (exposure, source, why string) {
	src := m.For(from)
	// checking if the Service names a class, if so only that class's controller decides, Kubernetes' service controller leaves a Service naming any class alone, and GKE's gives the class precedence over its annotations
	if cls != "" {
		// invoking classExposure, its defined below
		return m.classExposure(cls, ann, src)
	}
	var found, by, keys []string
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
			by, found, keys = append(by, k.Annotation+": "+v), append(found, x), append(keys, k.Annotation)
		}
	}
	// checking if any exposure annotation was found, if so they must all read the same, invoking keysAgree, its defined below
	if len(found) > 0 {
		went := strings.Join(by, ", ")
		if _, why := keysAgree(keys, found, ann); why != "" {
			return "", went, why
		}
		// checking if theres no platform to go by, if so an external reading is a decision, with no source cloud no key is positively its own
		if found[0] == "external" && src == nil {
			return "", went + ", with no source platform to say its key is the one that counts", unknownSource(strings.Join(keys, " and "))
		}
		return found[0], went, ""
	}
	// with no platform to go by, internal is the safe reading: a public load balancer is a choice to make, not to fall into
	if src == nil {
		return "internal", "no platform to go by, so the safe reading", ""
	}
	lb := &src.Translate.LoadBalancer
	def, went := lb.Default, src.Name+"'s default"
	// checking if a Service naming no class picks its provisioner by type, if so its that provisioner's default, and a type the rules don't know is a decision
	if t, v, ok := lb.TypeOf(ann); ok {
		if t == nil {
			return "", lb.Types.Annotation + ": " + v + ", a type SetDrift doesn't know", "Its annotation " + lb.Types.Annotation + " is " + value(v) + ", a load balancer type SetDrift doesn't know"
		}
		def, went = t.Default, "the default of "+src.Name+"'s "+lb.Types.Annotation+": "+v
	}
	if def == "internal" {
		return def, went, ""
	}
	// checking if the Service carries a key of the source's load balancer family the rules don't know, if so its a decision and never a public default
	// a setting known to leave the exposure alone, like a health check or cross-zone balancing, doesn't count, so only a spelling SetDrift has never seen stops the default
	if k := lb.UnknownKey(ann); k != "" {
		return "", k + ": " + ann[k] + ", a load balancer annotation SetDrift doesn't know", "It carries " + k + ", a load balancer annotation SetDrift doesn't know"
	}
	if def == "" {
		return "internal", "no default on " + src.Name + ", so the safe reading", ""
	}
	// checking if a class mutator may run, the profile lists it or the components aren't known, if so its webhook may give the Service a class whose default is internal, so the public default is a decision
	if mu := lb.Mutator; mu != nil && (!comps.Known || slices.Contains(comps.Names, mu.Component)) && lb.ClassDefaults[mu.Class] != def {
		if comps.Known {
			return "", "the source runs " + mu.Component + ", whose webhook gives a Service naming no class " + mu.Class + ", internal unless a scheme says otherwise",
				"The source runs the " + mu.What + ", whose webhook gives a Service with no class the class " + mu.Class + ". That class is internal unless a scheme says otherwise"
		}
		return "", "the source may run " + mu.Component + ", whose webhook gives a Service naming no class " + mu.Class + ", internal unless a scheme says otherwise",
			"The export didn't read the whole cluster, so SetDrift can't tell if the " + mu.What + " runs there. If it does, its webhook gives a Service with no class the class " + mu.Class + ", which is internal unless a scheme says otherwise"
	}
	return def, went, ""
}

// keysAgree takes the exposure keys found, what each reads and the annotations, and gives back the one reading they share, or why there's none, the first value no key knows, else that they disagree
func keysAgree(keys, found []string, ann map[string]string) (string, string) {
	for i, x := range found {
		if x == "" {
			return "", "Its annotation " + keys[i] + " is " + value(ann[keys[i]]) + ", a value SetDrift doesn't know"
		}
	}
	for _, x := range found {
		if x != found[0] {
			return "", "Its annotations " + strings.Join(keys, " and ") + " disagree, one says internal and another external"
		}
	}
	return found[0], ""
}

// value writes an annotation's value for a reason, quoted, or empty when its empty
func value(v string) string {
	if v == "" {
		return "empty"
	}
	return fmt.Sprintf("%q", v)
}

// unknownSource says why an external reading of what is a decision when the source's platform isn't known
func unknownSource(what string) string {
	return "The export doesn't say which cloud it came from, so SetDrift can't trust " + what + " to make it public"
}

// classExposure reads the exposure of a Service naming class cls on source src, nil when theres no platform to go by, by that class's controller alone, and gives back the exposure, what it went by and, for a decision, why
// a class whose platform's controllers read its exposure keys, like EKS's, reads those keys and no other cloud's, falling back to the class's default, any other known class takes its default and ignores annotations, and a class SetDrift doesn't know is a decision
// an external reading counts only when the class is the source's own, another cloud's controller never builds the source's load balancer, and with no source no class is positively its own, an internal reading counts from any cloud, its the safe side
func (m *Map) classExposure(cls string, ann map[string]string, src *Platform) (string, string, string) {
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		lb := &pl.Translate.LoadBalancer
		d, ok := lb.ClassDefaults[cls]
		if !ok {
			continue
		}
		x, went, what := d, "the default of "+pl.Name+"'s class "+cls, "the class "+cls
		// checking if the class's controller reads the platform's exposure keys, if so a key set decides, they must all read the same, invoking keysAgree, its defined above
		if lb.ClassesReadKeys {
			var found, by, keys []string
			for _, k := range lb.ExposureKeys() {
				if v, ok := ann[k.Annotation]; ok {
					found, by, keys = append(found, k.read(v)), append(by, k.Annotation+": "+v), append(keys, k.Annotation)
				}
			}
			if len(found) > 0 {
				r, why := keysAgree(keys, found, ann)
				if why != "" {
					return "", strings.Join(by, ", "), why
				}
				x, went, what = r, strings.Join(by, ", "), strings.Join(keys, " and ")+" on the class "+cls
			}
		}
		switch {
		case x == "external" && src == nil:
			return "", went + ", which only " + pl.Name + "'s controller builds", unknownSource(what)
		case x == "external" && pl.Distribution != src.Distribution:
			return "", went + ", which only " + pl.Name + "'s controller builds", "Its load balancer class " + cls + " is " + pl.Name + "'s, and only " + pl.Name + "'s controller builds it public, not " + src.Name + "'s"
		}
		return x, went, ""
	}
	return "", "load balancer class " + cls + ", which SetDrift doesn't know", "Its load balancer class " + cls + " is one SetDrift doesn't know, so its controller's default can't be read"
}

// OwnExposure reads the exposure the platform itself builds from its own exposure keys alone, by their own matching, internal when any reads internal, else external when one reads external, empty when none is set or none reads
// verify asks what the platform builds, so another cloud's keys, which its controller never reads, count for nothing
func (lb *LoadBalancer) OwnExposure(ann map[string]string) string {
	out := ""
	for _, k := range lb.ExposureKeys() {
		v, ok := ann[k.Annotation]
		if !ok {
			continue
		}
		switch k.read(v) {
		case "internal":
			return "internal"
		case "external":
			out = "external"
		}
	}
	return out
}

// ExposureKeys gives back the annotations the platform reads a load balancer's exposure from, its current one first, then the older ones
func (lb *LoadBalancer) ExposureKeys() []ExposureKey {
	return append([]ExposureKey{{Annotation: lb.Annotation, InternalValues: lb.InternalValues, ExternalValues: lb.ExternalValues, Exact: lb.Exact}}, lb.Older...)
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
