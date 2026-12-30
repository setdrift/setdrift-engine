// says what each load balancer and Ingress annotation of a platform does to who can connect, narrows, neutral or widens, from the platform's accessEffects
// every key the platform's load balancer or Ingress registry names has one, TestEveryCatalogKeyHasAnEffect holds it, and one with none counts as widening, so an unlisted key fails closed

package capability

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/platform"
)

// Effect is what a key does to who can reach a load balancer or Ingress
type Effect string

// the effects a key has
const (
	// Narrows lets fewer clients in, like source ranges, a security group replacing the managed one, a WAF or a sign-in
	Narrows Effect = "narrows"
	// Neutral leaves who connects alone, like a health check or a name
	Neutral Effect = "neutral"
	// Widens lets more clients in, or picks the exposure, like extra security groups, global access or the scheme
	Widens Effect = "widens"
)

// AccessEffects lists each of a platform's load balancer and Ingress annotations by its effect, a key ending in - or . is a prefix
// exposure keys, a class or type picking the controller, and the keys a translation writes for the exposure are widens, as each can make a load balancer public
type AccessEffects struct {
	Narrows []string `json:"narrows,omitempty"`
	Neutral []string `json:"neutral,omitempty"`
	Widens  []string `json:"widens,omitempty"`
	// Maps are the keys whose value is a comma-separated list of name=value settings, like the Load Balancer Controller's attributes, each setting with its own effect
	Maps []SettingsMap `json:"maps,omitempty"`
}

// SettingsMap is a key whose value is a comma-separated list of name=value settings, each named in one of its lists by its effect, a setting it doesn't name widens
type SettingsMap struct {
	// Keys are the annotations holding the same settings, like a Service's and an Ingress's load balancer attributes
	Keys    []string `json:"keys"`
	Narrows []string `json:"narrows,omitempty"`
	Neutral []string `json:"neutral,omitempty"`
	Widens  []string `json:"widens,omitempty"`
}

// matches tells if the map is for annotation k, by one of its keys or a prefix ending in - or .
func (s *SettingsMap) matches(k string) bool {
	return slices.ContainsFunc(s.Keys, func(key string) bool { return key == k || prefixKey(key) && strings.HasPrefix(k, key) })
}

// of gives back the effect of a value of the key, the strongest of its settings', widens over narrows over neutral, widens when a setting isn't named or the value doesn't parse as name=value pairs
// the value is split on commas and each part on its first =, as the Load Balancer Controller's map annotations are, a part with no = or an escaped comma doesn't parse here and widens
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/annotations/parser.go#L148-L172
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/annotations/parser.go#L216-L252
func (s *SettingsMap) of(v string) Effect {
	out := Neutral
	parts := SplitRanges(v)
	if len(parts) == 0 {
		return Widens
	}
	for _, part := range parts {
		name, _, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		switch {
		case !ok || name == "":
			return Widens
		case slices.Contains(s.Widens, name):
			return Widens
		case slices.Contains(s.Narrows, name):
			out = Narrows
		case slices.Contains(s.Neutral, name):
		default:
			return Widens
		}
	}
	return out
}

// settingsMap gives back the settings map for annotation k, nil when it's not one
func (e *AccessEffects) settingsMap(k string) *SettingsMap {
	for i := range e.Maps {
		if e.Maps[i].matches(k) {
			return &e.Maps[i]
		}
	}
	return nil
}

// of gives back the effect listed for annotation k, the exact key's or else the longest prefix's, and whether one is listed
// a settings map's key with no value read widens, as some value of it can
func (e *AccessEffects) of(k string) (Effect, bool) {
	if e.settingsMap(k) != nil {
		return Widens, true
	}
	best, eff := -1, Effect("")
	for _, l := range []struct {
		keys []string
		eff  Effect
	}{{e.Narrows, Narrows}, {e.Neutral, Neutral}, {e.Widens, Widens}} {
		for _, s := range l.keys {
			switch {
			case s == k:
				return l.eff, true
			case prefixKey(s) && strings.HasPrefix(k, s) && len(s) > best:
				best, eff = len(s), l.eff
			}
		}
	}
	return eff, best >= 0
}

// AccessEffect gives back what annotation k does to who connects on the platform, widens when the platform lists no effect for it, so an unknown key fails closed
func (pl *Platform) AccessEffect(k string) Effect {
	if e, ok := pl.Translate.AccessEffects.of(k); ok {
		return e
	}
	return Widens
}

// AccessEffectOf gives back what annotation k with value v does to who connects on the platform, a settings map's by each setting the value holds, otherwise as AccessEffect
func (pl *Platform) AccessEffectOf(k, v string) Effect {
	if sm := pl.Translate.AccessEffects.settingsMap(k); sm != nil {
		return sm.of(v)
	}
	return pl.AccessEffect(k)
}

// CatalogKeys gives back, sorted, every Service and Ingress annotation the platform's load balancer and Ingress registries name, less the family prefixes, which only say whose namespace a key is in
func (pl *Platform) CatalogKeys() []string {
	set := map[string]bool{}
	add := func(ks ...string) {
		for _, k := range ks {
			if k != "" {
				set[k] = true
			}
		}
	}
	lb := &pl.Translate.LoadBalancer
	for _, k := range lb.registryKeys(false) {
		add(k.Key)
	}
	in := &pl.Translate.Ingress
	add(in.ExposureAnnotation, in.SourceRanges, in.BackendProtocol, in.HealthCheckPath)
	for _, m := range []map[string]string{in.Internal, in.External, in.HTTPSOnly, in.HTTPSRedirect, in.Always} {
		add(slices.Collect(maps.Keys(m))...)
	}
	for _, r := range in.Controllers {
		for _, a := range r.Access {
			add(a.Key)
		}
		for _, h := range r.HTTPS {
			add(h.Key)
		}
		add(r.ExposureKeys...)
		add(r.Settings...)
		add(r.HealthCheckPath)
		if r.BackendProtocol != nil {
			add(r.BackendProtocol.Annotation)
		}
		if r.FrontendConfig != nil {
			add(r.FrontendConfig.Annotation)
		}
	}
	return slices.Sorted(maps.Keys(set))
}

// checkEffects tells if every catalog key of each platform has one effect, every listed key is a catalog key, and every access key narrows or widens, then marks each access key that widens
func (m *Map) checkEffects() error {
	for i := range m.Platforms {
		pl := &m.Platforms[i]
		e := &pl.Translate.AccessEffects
		keys := pl.CatalogKeys()
		seen := map[string]int{}
		for _, l := range [][]string{e.Narrows, e.Neutral, e.Widens} {
			for _, k := range l {
				seen[k]++
			}
		}
		for _, sm := range e.Maps {
			for _, k := range sm.Keys {
				seen[k]++
			}
			subs := map[string]int{}
			for _, l := range [][]string{sm.Narrows, sm.Neutral, sm.Widens} {
				for _, n := range l {
					if subs[n]++; subs[n] > 1 {
						return fmt.Errorf("%s: accessEffects map %s lists %s more than once", pl.Distribution, sm.Keys[0], n)
					}
				}
			}
			if len(subs) == 0 {
				return fmt.Errorf("%s: accessEffects map %v names no setting", pl.Distribution, sm.Keys)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(seen)) {
			if seen[k] > 1 {
				return fmt.Errorf("%s: accessEffects lists %s more than once", pl.Distribution, k)
			}
			if !slices.Contains(keys, k) {
				return fmt.Errorf("%s: accessEffects lists %s, which no load balancer or Ingress registry names", pl.Distribution, k)
			}
		}
		for _, k := range keys {
			if seen[k] == 0 {
				return fmt.Errorf("%s: %s has no access effect, list it under accessEffects narrows, neutral or widens", pl.Distribution, k)
			}
		}
		mark := func(as []AccessKey) error {
			for j := range as {
				if as[j].Key == "" {
					continue
				}
				switch pl.AccessEffect(as[j].Key) {
				case Neutral:
					return fmt.Errorf("%s: access key %s is listed neutral", pl.Distribution, as[j].Key)
				case Widens:
					as[j].Widens = true
				}
			}
			return nil
		}
		if err := mark(pl.Translate.LoadBalancer.Access); err != nil {
			return err
		}
		for j := range pl.Translate.Ingress.Controllers {
			if err := mark(pl.Translate.Ingress.Controllers[j].Access); err != nil {
				return err
			}
		}
	}
	return nil
}

// AccessChangingKeysOf takes annotations and gives back, sorted, those of platform d's load balancer namespace, a Service's, or its Ingress controllers', with ingress set, whose effect isn't neutral, a key of the namespace with no effect listed included, as widening
// it's every key of d's that may change who reaches an object on d, its access keys, exposure keys, the type picking the controller and every widening setting
func (m *Map) AccessChangingKeysOf(ann map[string]string, d platform.Distribution, ingress bool) []string {
	pl := m.For(d)
	if pl == nil {
		return nil
	}
	inSpace := func(k string) bool {
		if _, ok := pl.Translate.AccessEffects.of(k); ok {
			return true
		}
		if !ingress {
			return pl.Translate.LoadBalancer.InFamily(k)
		}
		// a family another controller reads too, like nginx's, which application routing reads, isn't the target's own
		return slices.Contains(m.IngressKeyOwners(k), d) && slices.ContainsFunc(pl.Translate.Ingress.Controllers, func(r IngressReader) bool { return r.InFamily(k) })
	}
	var out []string
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		if inSpace(k) && pl.AccessEffectOf(k, ann[k]) != Neutral {
			out = append(out, k)
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
