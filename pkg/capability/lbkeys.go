// says which cloud's load balancer controller reads a Service or Ingress annotation, from the key tables, the markers and each platform's load balancer registry, so a translation can drop every key the source's controller ignored

package capability

import (
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// RegistryKey is one annotation a platform's load balancer registry names, a prefix when Prefix is set
type RegistryKey struct {
	Key    string
	Prefix bool
}

// prefixKey tells if a registry name is a prefix, one ending in - or ., as the family, settings and held lists write them
func prefixKey(k string) bool {
	return strings.HasSuffix(k, "-") || strings.HasSuffix(k, ".")
}

// RegistryKeys gives back every annotation the platform's load balancer registry names for a Service, its exposure keys, class keys, type, family, settings, held keys, access keys, source ranges switch, TLS, idle timeout, private link and the keys a translation writes, sorted
func (lb *LoadBalancer) RegistryKeys() []RegistryKey {
	return lb.registryKeys(true)
}

// registryKeys is RegistryKeys, without the family prefixes unless family is set
func (lb *LoadBalancer) registryKeys(family bool) []RegistryKey {
	set := map[RegistryKey]bool{}
	add := func(k string, prefix bool) {
		if k != "" {
			set[RegistryKey{Key: k, Prefix: prefix}] = true
		}
	}
	for _, k := range lb.ExposureKeys() {
		add(k.Annotation, false)
	}
	for _, ks := range lb.ClassKeys {
		for _, k := range ks {
			add(k, false)
		}
	}
	if lb.Types != nil {
		add(lb.Types.Annotation, false)
	}
	for _, k := range lb.Family {
		if family {
			add(k, true)
		}
	}
	for _, k := range lb.Settings {
		add(k, prefixKey(k))
	}
	for _, h := range lb.Held {
		add(h.Key, prefixKey(h.Key))
	}
	for _, a := range lb.Access {
		add(a.Key, a.Prefix)
	}
	if lb.RangesOnly != nil {
		add(lb.RangesOnly.Annotation, false)
	}
	if lb.TLS != nil {
		add(lb.TLS.Certificate, false)
		add(lb.TLS.Ports, false)
	}
	if lb.IdleTimeout != nil {
		for _, k := range lb.IdleTimeout.Keys {
			add(k.Annotation, k.Prefix)
		}
	}
	if lb.PrivateLink != nil {
		add(lb.PrivateLink.Prefix, true)
	}
	for _, m := range []map[string]string{lb.Internal, lb.External} {
		for k := range m {
			add(k, false)
		}
	}
	return slices.SortedFunc(maps.Keys(set), func(a, b RegistryKey) int {
		if c := strings.Compare(a.Key, b.Key); c != 0 || a.Prefix == b.Prefix {
			return c
		}
		if a.Prefix {
			return 1
		}
		return -1
	})
}

// LoadBalancerKeyOwners gives back the platforms whose load balancer controllers read Service annotation k, by the key tables and the markers, none when its a key of no cloud's, like Kubernetes' own source ranges
// every key a platform's load balancer registry names is in its own namespace there and no other's, TestRegistryKeysOwned holds it, so the tables alone decide and a registry key can't fall outside them
func (m *Map) LoadBalancerKeyOwners(k string) []platform.Distribution {
	return m.ServiceAnnotationOwners(k)
}

// IngressKeyOwners gives back the platforms whose Ingress controllers read Ingress annotation k, by the markers and the key tables, none when its a key of no cloud's, like the class annotation
func (m *Map) IngressKeyOwners(k string) []platform.Distribution {
	set := map[platform.Distribution]bool{}
	for _, d := range m.IngressAnnotationOwners(k) {
		set[d] = true
	}
	for _, d := range m.tableOwners("keys", k) {
		set[d] = true
	}
	return m.ordered(set)
}

// IgnoredBy tells if a cloud key with these owners is one the source's controller ignored, a key of some cloud's that isn't the source's, false when the source isn't known, then any cloud's key may have applied
func (m *Map) IgnoredBy(owners []platform.Distribution, from platform.Distribution) bool {
	return m.For(from) != nil && len(owners) > 0 && !slices.Contains(owners, from)
}

// SourceIgnoredKeys takes a Service's annotations on source from, and gives back, sorted, the load balancer keys of other clouds it carries, which the source's controller ignored, the target's own included, none when the source isn't known
func (m *Map) SourceIgnoredKeys(ann map[string]string, from platform.Distribution) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if m.IgnoredBy(m.LoadBalancerKeyOwners(k), from) {
			out = append(out, k)
		}
	}
	return out
}

// SourceIgnoredIngressKeys is SourceIgnoredKeys for an Ingress, by IngressKeyOwners
func (m *Map) SourceIgnoredIngressKeys(ann map[string]string, from platform.Distribution) []string {
	var out []string
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if m.IgnoredBy(m.IngressKeyOwners(k), from) {
			out = append(out, k)
		}
	}
	return out
}

// AccessKeysOf takes annotations and gives back, sorted, those that are platform d's own access keys, the ones its controllers read to narrow or widen who connects, a Service's by its load balancer registry, an Ingress's by each Ingress controller's
// whatever their value, a key the source left open would still change what the target's controller lets in
func (m *Map) AccessKeysOf(ann map[string]string, d platform.Distribution, ingress bool) []string {
	pl := m.For(d)
	if pl == nil {
		return nil
	}
	keys := pl.Translate.LoadBalancer.Access
	if ingress {
		keys = nil
		for _, c := range pl.Translate.Ingress.Controllers {
			keys = append(keys, c.Access...)
		}
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if IsAccessKey(keys, k) {
			out = append(out, k)
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
