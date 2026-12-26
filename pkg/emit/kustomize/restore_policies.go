// writes RESTORE.md's network policy engines step, for the policy kinds only some engines enforce

package kustomize

import (
	"maps"
	"slices"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// policyEngines writes the step for the network policy kinds only some engines enforce, like CiliumNetworkPolicy, and kinds that look like policies SetDrift doesnt know
// they apply on any cluster that serves their CRDs and go unenforced where their engine doesnt run, so the step says which engine each needs, before applying
func (d *restoreData) policyEngines(p *playbook) {
	// invoking capability.Load for the policy table, its defined in pkg/capability/capability.go
	m, err := capability.Load()
	// checking if the table cant be loaded, if so the step is left out
	if err != nil {
		return
	}
	known, unknown := map[string]int{}, map[string]int{}
	rows := map[string]*capability.PolicyKind{}
	// going through what was written, counting the objects of each policy kind
	for _, w := range d.written {
		// invoking resourceGroupKind for the resource's api group and kind, its defined in platformset.go
		gk := resourceGroupKind(w.resource)
		row := m.PolicyKind(gk.Group, gk.Kind)
		switch {
		// checking if the table doesnt know the kind but its name ends in NetworkPolicy, if so its counted as unknown
		case row == nil && m.UnknownPolicy(gk.Group, gk.Kind):
			unknown[gk.Kind+"."+gk.Group]++
		// checking if its not a policy, or one every engine enforces like NetworkPolicy, if so its left out of the step
		case row == nil || row.AnyEngine:
		// otherwise its a known kind only some engines enforce, counted with its row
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
	p.printf("These policies apply on any cluster that serves their CRDs, and aren't enforced\n" +
		"unless their engine runs there. Run it on the target before applying.\n" +
		"`setdrift verify` checks each kind it knows, and fails where no engine enforces it.\n\n")
	p.printf("| Kind | Objects | Enforced by |\n|---|---|---|\n")
	// listing each known kind with the engines that enforce it
	for _, k := range slices.Sorted(maps.Keys(known)) {
		p.printf("| `%s` | %d | %s |\n", cell(k), known[k], cell(rows[k].Engines()))
	}
	// listing each unknown kind, which the user checks by hand
	for _, k := range slices.Sorted(maps.Keys(unknown)) {
		p.printf("| `%s` | %d | not known to SetDrift, verify doesn't check it |\n", cell(k), unknown[k])
	}
	p.printf("\n")
	// checking if some kinds arent known, if so the user is told to check them by hand
	if len(unknown) > 0 {
		p.printf("For %s, check by hand that the target runs the engine that enforces it.\n\n", strings.Join(slices.Sorted(maps.Keys(unknown)), ", "))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
