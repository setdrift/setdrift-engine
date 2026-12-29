// takes a StorageClass's pin to the source's zones off a translation to another cloud, where no node has the source's zone keys or zone names, as the user decides

package translate

import (
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// allowedZones takes a class's patch, its ref and the class, and has the user decide on its allowedTopologies, when it has them, on a translation to another cloud
// each driver reports zones under its own key and each cloud names its zones its own way, like topology.ebs.csi.aws.com/zone us-east-1a, topology.gke.io/zone us-central1-a
// and topology.disk.csi.azure.com/zone eastus2-1, so a pin copied as it is matches no node of the target and its claims stay Pending
// which target zones would mean the same can't be told from the export, so leave-out takes the pin off and the class makes each disk where its Pod runs, target-defaults takes it without asking
func (t *translator) allowedZones(p *Patch, ref string, c map[string]any) {
	at, _ := c["allowedTopologies"].([]any)
	// checking if the class pins no zones, if so its disks go wherever the driver puts them on either cloud
	if len(at) == 0 {
		return
	}
	pins := topologyText(at)
	src := clouds(t.m, []platform.Distribution{t.from})
	// the values from the export are escaped for RESTORE.md's table, shellmd is defined in internal/shellmd
	lost := Lost{What: shellmd.TextCell(ref) + "'s allowed zones", Why: fmt.Sprintf("its disks were made only where %s, %s's zones, which no %s node has", shellmd.TextCell(pins), src, t.tgt.Name),
		ToDo: fmt.Sprintf("If its disks must stay in some zones, add allowedTopologies back with the zone key and zone names %s's disk driver reports, which kubectl get nodes --show-labels shows", t.tgt.Name)}
	// checking if the mode takes the target's defaults, if so the pin goes without asking and is listed as lost
	if t.mode == ModeTargetDefaults {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/allowedTopologies"})
		p.Why = append(p.Why, fmt.Sprintf("its pin to %s's zones (%s) is taken off, as --mode target-defaults asks: no %s node has those zones", src, pins, t.tgt.Name))
		t.r.Lost = append(t.r.Lost, lost)
		return
	}
	what := fmt.Sprintf("%s makes its disks only where %s. Those zone keys and zone names are %s's, and no %s node has them, so its claims would stay Pending. leave-out takes the pin off, so each disk is made in the zone its Pod is scheduled to. To keep the disks in some zones, add the pin back by hand with %s's zone names",
		ref, pins, src, t.tgt.Name, t.tgt.Name)
	if t.decide(Decision{Feature: "storage-zones/" + qualifiedName(p), What: what, Options: []string{LeaveOut}, Basis: Fingerprint(c)}) == LeaveOut {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/allowedTopologies"})
		p.Why = append(p.Why, fmt.Sprintf("its pin to %s's zones (%s) is taken off, as decided: no %s node has those zones", src, pins, t.tgt.Name))
		t.r.Lost = append(t.r.Lost, lost)
	}
}

// topologyText writes a class's allowedTopologies for people, like topology.ebs.csi.aws.com/zone in us-east-1a, each term joined by or
func topologyText(at []any) string {
	var terms []string
	// going through each term, any of which allows a zone
	for _, term := range at {
		tm, _ := term.(map[string]any)
		exprs, _ := tm["matchLabelExpressions"].([]any)
		var parts []string
		// going through the term's expressions, all of which must hold
		for _, e := range exprs {
			em, _ := e.(map[string]any)
			vals, _ := em["values"].([]any)
			var vs []string
			for _, v := range vals {
				vs = append(vs, fmt.Sprint(v))
			}
			parts = append(parts, fmt.Sprintf("%v in %s", em["key"], strings.Join(vs, ", ")))
		}
		terms = append(terms, strings.Join(parts, " and "))
	}
	return strings.Join(terms, " or ")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
