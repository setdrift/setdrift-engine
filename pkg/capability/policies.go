// reads the network policy table, policies.yaml, which says which engines enforce each kind of network policy, so verify and translate can tell if a policy does anything on a cluster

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
	// Group is the kind's API group, like cilium.io
	Group string `json:"group"`
	// Kind is the kind, like CiliumNetworkPolicy
	Kind string `json:"kind"`
	// AnyEngine says every engine enforces it, like NetworkPolicy, EnforcedBy is empty then
	AnyEngine bool `json:"anyEngine,omitempty"`
	// EnforcedBy are the engines that do, by the names netpolicy.Detect gives
	EnforcedBy []string `json:"enforcedBy,omitempty"`
}

// Policies is the policy table, every kind SetDrift checks
type Policies struct {
	// Kinds are the table's rows, one per kind
	Kinds []PolicyKind `json:"kinds"`
}

// Key is how a kind is written for people and in a decision, kind.group, like CiliumNetworkPolicy.cilium.io
func (k PolicyKind) Key() string { return k.Kind + "." + k.Group }

// Engines says who enforces the kind, for a message, like Cilium or GKE Dataplane V2
func (k PolicyKind) Engines() string {
	// checking if every engine enforces it, if so it says any engine
	if k.AnyEngine {
		return "any network policy engine"
	}
	// invoking join to list the engines, its defined in clouds.go
	return join(k.EnforcedBy, "or")
}

// EnforcedHere takes a netpolicy.Detect result and tells if it names an engine that enforces the kind
func (k PolicyKind) EnforcedHere(detected string) bool {
	// invoking netpolicy.Engines to split the result into engine names, its defined in pkg/netpolicy/netpolicy.go
	es := netpolicy.Engines(detected)
	// checking if every engine enforces the kind, if so any engine at all is enough
	if k.AnyEngine {
		return len(es) > 0
	}
	return slices.ContainsFunc(es, func(e string) bool { return slices.Contains(k.EnforcedBy, e) })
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
