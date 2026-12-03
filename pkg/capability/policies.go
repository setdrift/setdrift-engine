package capability

import (
	"fmt"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/netpolicy"
	"sigs.k8s.io/yaml"
)

// PolicyKind is one kind of network policy and the engines that enforce it, a row of policies.yaml
// a policy applies on any cluster that serves its kind, but only does anything where one of these engines runs
type PolicyKind struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	// AnyEngine says every engine enforces it, like NetworkPolicy, EnforcedBy is empty then
	AnyEngine bool `json:"anyEngine,omitempty"`
	// EnforcedBy are the engines that do, by the names netpolicy.Detect gives
	EnforcedBy []string `json:"enforcedBy,omitempty"`
}

// Policies is the policy table, every kind SetDrift checks
type Policies struct {
	Kinds []PolicyKind `json:"kinds"`
}

// Key is how a kind is written for people and in a decision, kind.group, like CiliumNetworkPolicy.cilium.io
func (k PolicyKind) Key() string { return k.Kind + "." + k.Group }

// Engines says who enforces the kind, for a message, like Cilium or GKE Dataplane V2
func (k PolicyKind) Engines() string {
	if k.AnyEngine {
		return "any network policy engine"
	}
	return join(k.EnforcedBy, "or")
}

// EnforcedHere tells if a netpolicy.Detect result names an engine that enforces the kind
func (k PolicyKind) EnforcedHere(detected string) bool {
	es := netpolicy.Engines(detected)
	if k.AnyEngine {
		return len(es) > 0
	}
	return slices.ContainsFunc(es, func(e string) bool { return slices.Contains(k.EnforcedBy, e) })
}

// PolicyKind gives back the table's row for a group and kind, nil when its not a policy SetDrift knows
func (m *Map) PolicyKind(group, kind string) *PolicyKind {
	for i, k := range m.Policies.Kinds {
		if k.Group == group && k.Kind == kind {
			return &m.Policies.Kinds[i]
		}
	}
	return nil
}

// UnknownPolicy tells if a kind looks like a network policy the table doesnt know, a kind ending in NetworkPolicy
// only that suffix, Cilium's CiliumEgressGatewayPolicy and the like route traffic rather than allow or deny it
func (m *Map) UnknownPolicy(group, kind string) bool {
	return strings.HasSuffix(kind, "NetworkPolicy") && m.PolicyKind(group, kind) == nil
}

// readPolicies reads the embedded policy table
func readPolicies() (Policies, error) {
	var p Policies
	b, err := files.ReadFile("policies.yaml")
	if err != nil {
		return p, err
	}
	// UnmarshalStrict so a misspelled key fails instead of being ignored
	if err := yaml.UnmarshalStrict(b, &p); err != nil {
		return p, fmt.Errorf("policies.yaml: %w", err)
	}
	return p, nil
}

// check checks the policy table, every row names a group, a kind and engines netpolicy can detect, once
func (p Policies) check() []string {
	var errs []string
	known := netpolicy.Names()
	seen := map[string]bool{}
	for _, k := range p.Kinds {
		where := "policies.yaml: " + k.Key()
		switch {
		case k.Group == "" || k.Kind == "":
			errs = append(errs, where+": needs a group and a kind")
		case seen[k.Key()]:
			errs = append(errs, where+": listed twice")
		case k.AnyEngine == (len(k.EnforcedBy) > 0):
			errs = append(errs, where+": needs either anyEngine or enforcedBy, not both")
		}
		seen[k.Key()] = true
		for _, e := range k.EnforcedBy {
			// checking if the engine is one Detect names, if not the row could never match and verify would always fail
			if !slices.Contains(known, e) {
				errs = append(errs, fmt.Sprintf("%s: enforcedBy names %q, which isn't an engine SetDrift detects (%s)", where, e, strings.Join(known, ", ")))
			}
		}
	}
	return errs
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
