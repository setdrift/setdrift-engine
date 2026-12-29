// reads what a StorageClass, a Service or an Ingress is by the platforms' settings, a class's storage tier and a load balancer's exposure, which translate and diff both go by

package capability

import (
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

// ServiceExposure reads a load balancer Service's exposure, internal or external, from its class and annotations on the platform that owns them, else by the default of platform from, and says what it went by
// the exposure is empty when an exposure annotation has a value it doesn't know, or two of them disagree: an internal load balancer must never be guessed public
func (m *Map) ServiceExposure(cls string, ann map[string]string, from platform.Distribution) (exposure, source string) {
	var found, by []string
	for _, pl := range m.Platforms {
		lb := pl.Translate.LoadBalancer
		keys := append([]ExposureKey{{Annotation: lb.Annotation, InternalValues: lb.InternalValues, ExternalValues: lb.ExternalValues}}, lb.Older...)
		// going through the platform's exposure annotations, its current one first, then the older ones it still reads
		for _, k := range keys {
			v, ok := ann[k.Annotation]
			if !ok {
				continue
			}
			by = append(by, k.Annotation+": "+v)
			// a key the platform reads exactly matches its values as written, so False on the legacy AWS key is a decision, not external
			same := func(x string) bool { return strings.EqualFold(x, v) }
			if k.Exact {
				same = func(x string) bool { return x == v }
			}
			switch {
			case slices.ContainsFunc(k.InternalValues, same):
				found = append(found, "internal")
			case slices.ContainsFunc(k.ExternalValues, same):
				found = append(found, "external")
			default:
				found = append(found, "")
			}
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
	for _, pl := range m.Platforms {
		if d, ok := pl.Translate.LoadBalancer.ClassDefaults[cls]; ok {
			return d, "the default of " + pl.Name + "'s class " + cls
		}
	}
	// checking if a Service naming no class hands itself to the AWS Load Balancer Controller by its type, if so its internal, the controller's default with no scheme
	if t := ann[platform.LBCTypeAnnotation]; cls == "" && slices.Contains(platform.LBCTypes, t) {
		return "internal", "the AWS Load Balancer Controller's default for " + platform.LBCTypeAnnotation + ": " + t
	}
	if src := m.For(from); src != nil && src.Translate.LoadBalancer.Default != "" {
		return src.Translate.LoadBalancer.Default, src.Name + "'s default"
	}
	// with no platform to go by, internal is the safe reading: a public load balancer is a choice to make, not to fall into
	return "internal", "no platform to go by, so the safe reading"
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
