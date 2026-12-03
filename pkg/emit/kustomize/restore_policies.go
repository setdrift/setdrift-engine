package kustomize

import (
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// policyEngines writes the step for the network policy kinds only some engines enforce, like CiliumNetworkPolicy, and kinds that look like policies SetDrift doesnt know
// they apply on any cluster that serves their CRDs and do nothing where their engine doesnt run, so the step says which engine each needs, before applying
func (d *restoreData) policyEngines(p *playbook) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	if err != nil {
		return
	}
	known, unknown := map[string]int{}, map[string]int{}
	rows := map[string]*capability.PolicyKind{}
	for _, w := range d.written {
		// invoking resourceGroupKind for the resource's api group and kind, its defined in platformset.go
		gk := resourceGroupKind(w.resource)
		row := m.PolicyKind(gk.Group, gk.Kind)
		switch {
		case row == nil && m.UnknownPolicy(gk.Group, gk.Kind):
			unknown[gk.Kind+"."+gk.Group]++
		// checking if its NetworkPolicy, or not a policy, if so every engine enforces it, or theres nothing to say
		case row == nil || row.AnyEngine:
		default:
			known[row.Key()]++
			rows[row.Key()] = row
		}
	}
	// checking if the export has no such kinds, if so theres no step
	if len(known) == 0 && len(unknown) == 0 {
		return
	}
	p.section("Network policy engines")
	p.printf("These policies apply on any cluster that serves their CRDs, and do nothing\n" +
		"unless their engine runs there. Run it on the target before applying.\n" +
		"`setdrift verify` checks each kind it knows, and fails where nothing enforces it.\n\n")
	p.printf("| Kind | Objects | Enforced by |\n|---|---|---|\n")
	for _, k := range slices.Sorted(maps.Keys(known)) {
		p.printf("| `%s` | %d | %s |\n", cell(k), known[k], cell(rows[k].Engines()))
	}
	for _, k := range slices.Sorted(maps.Keys(unknown)) {
		p.printf("| `%s` | %d | not known to SetDrift, nothing checks it |\n", cell(k), unknown[k])
	}
	p.printf("\n")
	// checking if some kinds arent known, if so the user is told to check them by hand
	if len(unknown) > 0 {
		p.printf("For %s, check by hand that the target runs the engine that enforces it.\n\n", strings.Join(slices.Sorted(maps.Keys(unknown)), ", "))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
