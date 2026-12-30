// reads the network policy table, policies.yaml, which says which engines enforce each kind of network policy, so verify and translate can tell if a policy does anything on a cluster

package capability

import (
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/version"

	"setdrift.io/setdrift-engine/pkg/netpolicy"
	"setdrift.io/setdrift-engine/pkg/redact"
	"sigs.k8s.io/yaml"
)

// PolicyKind is one kind of network policy and the engines that enforce it, a row of policies.yaml
// a policy applies on any cluster that serves its kind, but only does anything where one of these engines runs
type PolicyKind struct {
	// Group is the kind's API group, like cilium.io
	Group string `json:"group"`
	// Kind is the kind, like CiliumNetworkPolicy
	Kind string `json:"kind"`
	// AnyEngine says every engine enforces it, like NetworkPolicy, EnforcedBy is empty then
	AnyEngine bool `json:"anyEngine,omitempty"`
	// EnforcedBy are the engines that do, by the names netpolicy.Detect gives, each from a version on when it says so
	EnforcedBy []EngineRange `json:"enforcedBy,omitempty"`
}

// EngineRange is one engine that enforces a kind, and the versions it does in when that isnt every version
type EngineRange struct {
	// Engine is the engine, by the name netpolicy.Detect gives
	Engine string `json:"engine"`
	// Min is the first version that enforces the kind, empty for every version before MaxExclusive
	Min string `json:"min,omitempty"`
	// MaxExclusive is the first version that doesnt anymore, empty when every version from Min does
	MaxExclusive string `json:"maxExclusive,omitempty"`
	// Setting is a key of the engine's settings ConfigMap that has to be "true" for it to enforce the kind, like Cilium's enable-k8s-cluster-network-policy, empty when none does
	Setting string `json:"setting,omitempty"`
	// SettingOffBefore is the first version whose default for Setting SetDrift doesnt know, before it a missing key reads as off, from it as unknown
	SettingOffBefore string `json:"settingOffBefore,omitempty"`
	// SettingOffByDefault says a missing key is off in every version, like OVN-Kubernetes's enable-admin-network-policy, so the version isnt needed
	SettingOffByDefault bool `json:"settingOffByDefault,omitempty"`
}

// needsVersion tells if the engine's version has to be read to tell if it enforces the kind, a row with only a setting that has a default in every version doesnt
func (r EngineRange) needsVersion() bool {
	return r.Min != "" || r.MaxExclusive != "" || (r.Setting != "" && !r.SettingOffByDefault)
}

// EngineFacts is what was read about a cluster's engines, for EnforcedAt
type EngineFacts struct {
	// Versions are each engine's version, keyed by engine, empty or missing when it couldnt be read
	Versions map[string]string
	// Settings are each engine's settings, keyed by engine and then key, as netpolicy.Settings gives them, an engine missing when its ConfigMap couldnt be read
	Settings map[string]map[string]string
}

// Describe says the engine and the versions it enforces in, for a message, like Calico 3.29.0 or later and before 3.32.0, or GKE Dataplane V2 on GKE 1.36.0-gke.4447000 or later
func (r EngineRange) Describe() string {
	out := r.Engine
	// checking if theres a first version, if so its said, as GKE's for GKE Dataplane V2
	if r.Min != "" {
		at := strings.TrimPrefix(r.Min, "v")
		if r.Engine == netpolicy.GKEDataplaneV2 {
			at = "on GKE " + at
		}
		out += " " + at + " or later"
	}
	// checking if theres a last version, if so the one it stopped in is said
	if r.MaxExclusive != "" {
		at := strings.TrimPrefix(r.MaxExclusive, "v")
		if r.Engine == netpolicy.GKEDataplaneV2 {
			at = "GKE " + at
		}
		if r.Min != "" {
			out += " and"
		}
		out += " before " + at
	}
	// checking if it needs a setting on, if so its named
	if r.Setting != "" {
		out += " with " + r.Setting + " turned on"
	}
	return out
}

// Ranged tells if the engine enforces the kind only in some versions or with a setting on, so its version has to be read
func (r EngineRange) Ranged() bool { return r.Min != "" || r.MaxExclusive != "" || r.Setting != "" }

// Policies is the policy table, every kind SetDrift checks
type Policies struct {
	// Kinds are the table's rows, one per kind
	Kinds []PolicyKind `json:"kinds"`
}

// Key is how a kind is written for people and in a decision, kind.group, like CiliumNetworkPolicy.cilium.io
func (k PolicyKind) Key() string { return k.Kind + "." + k.Group }

// Engines says who enforces the kind, with the versions when only some do, for a message, like Cilium or GKE Dataplane V2, or Calico 3.32.0 or later or Cilium 1.20.0 or later
func (k PolicyKind) Engines() string {
	// checking if every engine enforces it, if so it says any engine
	if k.AnyEngine {
		return "any network policy engine"
	}
	var es []string
	ranged := false
	// going through the engines, each said with its versions, invoking Describe for that, its defined above
	for _, r := range k.EnforcedBy {
		es = append(es, r.Describe())
		ranged = ranged || r.Ranged()
	}
	// checking if any engine is said with its versions and theres more than two, if so a comma goes before or, so "or later" doesnt run into the next engine
	if ranged && len(es) > 2 {
		return strings.Join(es[:len(es)-1], ", ") + ", or " + es[len(es)-1]
	}
	// invoking join to list the engines, its defined in clouds.go
	return join(es, "or")
}

// EngineNames gives back the names of the engines that enforce the kind, in the table's order
func (k PolicyKind) EngineNames() []string {
	var out []string
	for _, r := range k.EnforcedBy {
		out = append(out, r.Engine)
	}
	return out
}

// EnforcedHere takes a netpolicy.Detect result and tells if it names an engine that enforces the kind
func (k PolicyKind) EnforcedHere(detected string) bool {
	// invoking netpolicy.Engines to split the result into engine names, its defined in pkg/netpolicy/netpolicy.go
	es := netpolicy.Engines(detected)
	// checking if every engine enforces the kind, if so any engine at all is enough
	if k.AnyEngine {
		return len(es) > 0
	}
	return slices.ContainsFunc(es, func(e string) bool { return slices.Contains(k.EngineNames(), e) })
}

// EnforcementState is what EnforcedAt found
type EnforcementState int

// the states EnforcedAt gives
const (
	// NotEnforced means no engine here enforces the kind, none of its engines runs or each one that does is outside its versions
	NotEnforced EnforcementState = iota
	// Enforced means an engine here enforces the kind
	Enforced
	// VersionUnknown means one of its engines runs here but its version, or the setting it needs, couldnt be read, so theres no telling
	VersionUnknown
)

// Enforcement is what EnforcedAt found, and the engine it found it for
type Enforcement struct {
	// State is whether the kind is enforced
	State EnforcementState
	// Engine is the engine that decided it, empty when none of the kind's engines runs
	Engine string
	// Version is the engine's version as read, empty when unknown
	Version string
	// Range is the engine's row in the table, with the versions it enforces in
	Range EngineRange
	// Reason says why an engine that runs here doesnt enforce the kind, like Calico v3.32.1, which stopped enforcing AdminNetworkPolicy in v3.32.0
	Reason string
	// SettingUnknown says its the engine's setting, not its version, that couldnt be read
	SettingUnknown bool
}

// EnforcedAt takes a netpolicy.Detect result and what was read about its engines, and tells if an engine here enforces the kind at the version it runs, with the settings it has
// an engine missing from the versions, or with an empty one, reads as version unknown when the kind needs its version, never as enforced, and the same for a setting
// an engine that enforces beats one whose version is unknown, which beats one outside its versions
func (k PolicyKind) EnforcedAt(detected string, facts EngineFacts) Enforcement {
	versions := facts.Versions
	es := netpolicy.Engines(detected)
	// checking if every engine enforces the kind, if so any engine at all is enough, at any version
	if k.AnyEngine {
		if len(es) > 0 {
			return Enforcement{State: Enforced, Engine: es[0], Version: versions[es[0]]}
		}
		return Enforcement{}
	}
	var unknown, outside *Enforcement
	// going through the kind's engines in the table's order
	for _, r := range k.EnforcedBy {
		// checking if the engine runs here, if not its skipped
		if !slices.Contains(es, r.Engine) {
			continue
		}
		v := versions[r.Engine]
		// checking if any version enforces the kind, if so it does
		if !r.Ranged() {
			return Enforcement{State: Enforced, Engine: r.Engine, Version: v, Range: r}
		}
		var got *version.Version
		why := ""
		// checking if the version is needed, if so invoking engineVersion to read it, its defined below
		if r.needsVersion() {
			var err error
			got, err = engineVersion(r.Engine, v)
			// checking if the version is missing or unreadable, if so its unknown
			if err != nil {
				if unknown == nil {
					unknown = &Enforcement{State: VersionUnknown, Engine: r.Engine, Version: v, Range: r}
				}
				continue
			}
			// invoking r.why to tell if the version is outside the range, its defined below
			why = r.why(k.Kind, v, got)
		}
		// checking if its inside and needs a setting, if so invoking r.setting to read it, its defined below
		if why == "" && r.Setting != "" {
			var known bool
			if why, known = r.setting(k.Kind, v, got, facts.Settings); !known {
				if unknown == nil {
					unknown = &Enforcement{State: VersionUnknown, Engine: r.Engine, Version: v, Range: r, SettingUnknown: true}
				}
				continue
			}
		}
		// checking if its inside, if so the engine enforces the kind
		if why == "" {
			return Enforcement{State: Enforced, Engine: r.Engine, Version: v, Range: r}
		}
		if outside == nil {
			outside = &Enforcement{State: NotEnforced, Engine: r.Engine, Version: v, Range: r, Reason: why}
		}
	}
	// checking which was found, an unknown version first
	switch {
	case unknown != nil:
		return *unknown
	case outside != nil:
		return *outside
	}
	return Enforcement{}
}

// setting takes the kind, the engine's version as read and parsed, and every engine's settings, and gives back why the engine's setting keeps it from enforcing the kind, empty when it doesnt, and whether the setting could be told
// "true" is on and "false" off, in any case, a missing key is off with SettingOffByDefault or before SettingOffBefore, and anything else, or an engine whose ConfigMap wasnt read, cant be told
// v is nil when the version wasnt needed
func (r EngineRange) setting(kind, raw string, v *version.Version, settings map[string]map[string]string) (string, bool) {
	s, read := settings[r.Engine]
	// checking if the engine's ConfigMap wasnt read, if so the setting cant be told
	if !read {
		return "", false
	}
	off := fmt.Sprintf("%s with %s turned off in %s, so it doesn't enforce %s", EngineLabel(r.Engine, raw), r.Setting, netpolicy.SettingsPlace(r.Engine), kind)
	val, has := s[r.Setting]
	// checking what the key says, on, off, or missing, which is off by default in the versions before SettingOffBefore
	switch {
	case has && strings.EqualFold(val, "true"):
		return "", true
	case has && strings.EqualFold(val, "false"):
		return off, true
	case !has && (r.SettingOffByDefault || (r.SettingOffBefore != "" && v != nil && v.LessThan(version.MustParseSemantic(r.SettingOffBefore)))):
		return off + " (it's off unless set)", true
	}
	return "", false
}

// engineVersion takes an engine and its version as read and parses it, an empty one is an error
// GKE Dataplane V2's version is GKE's, like 1.36.0-gke.4447000, and keeps its build number, which is compared as a number
// any other engine's drops what follows its release, so GKE's Calico v3.32.0-gke.1 counts as v3.32.0
func engineVersion(engine, v string) (*version.Version, error) {
	// checking if theres no version, if so its unknown
	if v == "" {
		return nil, fmt.Errorf("no version")
	}
	got, err := version.ParseSemantic(v)
	if err != nil {
		return nil, err
	}
	// checking if its an engine of its own release, if so the suffix is dropped
	if engine != netpolicy.GKEDataplaneV2 {
		got = version.MajorMinor(got.Major(), got.Minor()).WithPatch(got.Patch())
	}
	return got, nil
}

// why takes the kind, an engine's version as read and parsed, and gives back why that version doesnt enforce the kind, empty when it does
func (r EngineRange) why(kind, raw string, v *version.Version) string {
	// invoking versionLabel to write the engine's version for people, its defined below
	at := VersionLabel(r.Engine, raw)
	// checking if its before the first version, or at or after the last, if so its said which
	if r.Min != "" && v.LessThan(version.MustParseSemantic(r.Min)) {
		return fmt.Sprintf("%s %s, which enforces %s only from %s", r.Engine, at, kind, strings.TrimPrefix(VersionLabel(r.Engine, r.Min), "on "))
	}
	if r.MaxExclusive != "" && v.AtLeast(version.MustParseSemantic(r.MaxExclusive)) {
		return fmt.Sprintf("%s %s, which stopped enforcing %s in %s", r.Engine, at, kind, strings.TrimPrefix(VersionLabel(r.Engine, r.MaxExclusive), "on "))
	}
	return ""
}

// EngineLabel takes an engine and its version and writes both for people, like Calico v3.32.1, or the engine alone when the version is empty
func EngineLabel(engine, v string) string {
	// checking if theres no version, if so the engine is said alone
	if v == "" {
		return engine
	}
	return engine + " " + VersionLabel(engine, v)
}

// VersionLabel takes an engine and a version and writes it for people, like v3.32.1, or on GKE 1.36.0-gke.4447000 for GKE Dataplane V2
func VersionLabel(engine, v string) string {
	v = strings.TrimPrefix(v, "v")
	// checking if its GKE's version, if so its said as GKE's
	if engine == netpolicy.GKEDataplaneV2 {
		return "on GKE " + v
	}
	return "v" + v
}

// PolicyKind takes a group and kind and gives back the table's row for it, nil when its not a policy SetDrift knows
func (m *Map) PolicyKind(group, kind string) *PolicyKind {
	// going through the rows
	for i, k := range m.Policies.Kinds {
		// checking if its this row, if so it goes back
		if k.Group == group && k.Kind == kind {
			return &m.Policies.Kinds[i]
		}
	}
	return nil
}

// UnknownPolicy takes a group and kind and tells if it looks like a network policy the table doesnt know, a kind ending in NetworkPolicy
// only that suffix counts, Cilium's CiliumEgressGatewayPolicy and the like route traffic rather than allow or deny it
func (m *Map) UnknownPolicy(group, kind string) bool {
	return strings.HasSuffix(kind, "NetworkPolicy") && m.PolicyKind(group, kind) == nil
}

// readPolicies reads the embedded policies.yaml and gives back the policy table
func readPolicies() (Policies, error) {
	var p Policies
	b, err := files.ReadFile("policies.yaml")
	if err != nil {
		return p, err
	}
	// parsing strictly so a misspelled key fails instead of being ignored
	if err := yaml.UnmarshalStrict(b, &p); err != nil {
		return p, fmt.Errorf("policies.yaml: %w", err)
	}
	return p, nil
}

// check checks the policy table and gives back its problems, every row names a group, a kind and engines netpolicy can detect, once
func (p Policies) check() []string {
	var errs []string
	// invoking netpolicy.Names for the engines SetDrift detects, its defined in pkg/netpolicy/netpolicy.go
	known := netpolicy.Names()
	seen := map[string]bool{}
	// checking each row
	for _, k := range p.Kinds {
		where := "policies.yaml: " + k.Key()
		// checking if the row lacks a group or kind, is listed twice, or has both or neither of anyEngine and enforcedBy
		switch {
		case k.Group == "" || k.Kind == "":
			errs = append(errs, where+": needs a group and a kind")
		case seen[k.Key()]:
			errs = append(errs, where+": listed twice")
		case k.AnyEngine == (len(k.EnforcedBy) > 0):
			errs = append(errs, where+": needs either anyEngine or enforcedBy, not both")
		}
		seen[k.Key()] = true
		// going through the engines the row names
		for _, r := range k.EnforcedBy {
			// checking if the engine is one Detect names, if not the row could never match and verify would always fail
			if !slices.Contains(known, r.Engine) {
				errs = append(errs, fmt.Sprintf("%s: enforcedBy names %q, which isn't an engine SetDrift detects (%s)", where, r.Engine, strings.Join(known, ", ")))
			}
			// invoking r.problem to check the engine's versions, its defined below
			if p := r.problem(); p != "" {
				errs = append(errs, fmt.Sprintf("%s: %s %s", where, r.Engine, p))
			}
			// checking if the setting is one netpolicy reads for the engine, if not it would always read as unknown
			if r.Setting != "" && !slices.Contains(netpolicy.SettingKeys(r.Engine), r.Setting) {
				errs = append(errs, fmt.Sprintf("%s: %s setting %q isn't one SetDrift reads for it", where, r.Engine, r.Setting))
			}
		}
	}
	return errs
}

// problem checks an engine's versions and gives back whats wrong with them, empty when nothing is, each must parse and min must come before maxExclusive
func (r EngineRange) problem() string {
	// checking if a setting's default is given without the setting, if so it means nothing
	if (r.SettingOffBefore != "" || r.SettingOffByDefault) && r.Setting == "" {
		return "has a setting default without a setting"
	}
	// checking if both defaults are given, if so they disagree
	if r.SettingOffBefore != "" && r.SettingOffByDefault {
		return "has both settingOffBefore and settingOffByDefault"
	}
	if r.SettingOffBefore != "" {
		if _, err := version.ParseSemantic(r.SettingOffBefore); err != nil {
			return fmt.Sprintf("has a version that doesn't parse, %q: %s", r.SettingOffBefore, redact.Scrub(err))
		}
	}
	var vs []*version.Version
	// going through min and maxExclusive, each one given must parse
	for _, s := range []string{r.Min, r.MaxExclusive} {
		if s == "" {
			vs = append(vs, nil)
			continue
		}
		v, err := version.ParseSemantic(s)
		if err != nil {
			return fmt.Sprintf("has a version that doesn't parse, %q: %s", s, redact.Scrub(err))
		}
		vs = append(vs, v)
	}
	// checking if both are given and min isnt below maxExclusive, if so no version could enforce the kind
	if vs[0] != nil && vs[1] != nil && !vs[0].LessThan(vs[1]) {
		return fmt.Sprintf("has min %s at or above maxExclusive %s", r.Min, r.MaxExclusive)
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
