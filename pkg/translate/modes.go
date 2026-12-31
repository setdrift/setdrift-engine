// what the modes target-defaults and source-floor change, for the settings a target profile leaves unsaid
// match is every translation before v0.5.0, and its code paths are the ones in translate.go, these only branch off them

package translate

import (
	"fmt"
	"slices"
	"strconv"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// BelowSource is the choice that writes a class below what the source's had, for a source-floor translation the target can't match
const BelowSource = "below-source"

// tierRank orders the block storage tiers from least to most, so source-floor raises a class to the lowest tier that holds what the source had
var tierRank = []string{"hdd", "general-ssd", "premium-ssd", "extreme"}

// policyDefault takes a network policy decision's default under match and gives back the mode's
// target-defaults accepts policies the target doesn't enforce, source-floor gives no default, so the user must choose
func (t *translator) policyDefault(def string) string {
	switch t.mode {
	case ModeTargetDefaults:
		return AcceptUnenforced
	case ModeSourceFloor:
		return ""
	}
	return def
}

// defaultTier takes the tier a class maps to and gives back the target's default class written as a tier, with why, for target-defaults
// a shared-file class stays shared-file, the target's default class is a disk, nil when the target names no default class
func (t *translator) defaultTier(tt *capability.StorageTier) (*capability.StorageTier, string) {
	dc := t.tgt.Translate.DefaultClass
	if dc == nil || tt.Tier == "shared-file" {
		return nil, ""
	}
	base := t.targetTier(dc.Tier)
	if base == nil {
		return nil, ""
	}
	d := *base
	d.Promote, d.PromoteAbove, d.Fallback, d.MinSizeGi = "", 0, "", 0
	if dc.Class != nil {
		d.Class = *dc.Class
		d.Performance = nil
	}
	why := fmt.Sprintf("written as %s's default class, %s, as --mode target-defaults asks", t.tgt.Name, cmpName(dc.Name, d.Tier))
	// checking if the cluster marks another class of the same disks default, if so the reason names both
	if dc.Marked != "" {
		why = fmt.Sprintf("written as %s, the same disks as %s's default class %s, as --mode target-defaults asks", dc.Name, t.tgt.Name, dc.Marked)
	}
	if dc.Name == "" {
		why = fmt.Sprintf("written as %s's general-purpose class, %s, as --mode target-defaults asks: %s clusters mark no class default", t.tgt.Name, d.Tier, t.tgt.Name)
	}
	return &d, why
}

// cmpName gives back the class's name when the platform has one, else its tier
func cmpName(name, tier string) string {
	if name != "" {
		return name
	}
	return tier
}

// holds tells if a tier's class takes the source's IOPS and throughput, a value of zero asks nothing
// the throughput is in the source class's unit, converted to the tier's before its maximum is checked, like EBS's MiB/s against Azure's MB/s
func holds(src, tt *capability.StorageTier, iops, thr int) bool {
	pf := tt.Performance
	if thr > 0 && pf != nil && src != nil && src.Performance != nil {
		thr = convertThroughput(thr, src.Performance, pf)
	}
	if iops > 0 && (pf == nil || pf.IOPS == "" || (pf.MaxIOPS > 0 && iops > pf.MaxIOPS)) {
		return false
	}
	if thr > 0 && (pf == nil || pf.Throughput == "" || (pf.MaxThroughput > 0 && thr > pf.MaxThroughput)) {
		return false
	}
	return true
}

// floorOf takes a source class's tier and the IOPS and throughput it sets, and gives back its floor, what its disks got: each value it sets, else its tier's baseline, what a disk of it gets without it set
// from says which came from the baseline, so they're said as the baseline and not as a setting of the source's
func floorOf(src *capability.StorageTier, iops, thr int) (fi, ft int, baseI, baseT bool) {
	fi, ft = iops, thr
	if src == nil || src.Performance == nil {
		return fi, ft, false, false
	}
	if fi == 0 && src.Performance.BaseIOPS > 0 {
		fi, baseI = src.Performance.BaseIOPS, true
	}
	if ft == 0 && src.Performance.BaseThroughput > 0 {
		ft, baseT = src.Performance.BaseThroughput, true
	}
	// checking if the throughput follows the IOPS, like io2's, if so its what they gave
	if pf := src.Performance; ft == 0 && pf.Throughput == "" && pf.ThroughputAt(fi) > 0 {
		ft, baseT = pf.ThroughputAt(fi), true
	}
	// checking if the IOPS follow the throughput, like Hyperdisk Throughput's, if so its what it gave
	if pf := src.Performance; fi == 0 && pf.IOPS == "" && pf.IOPSAt(ft) > 0 {
		fi, baseI = pf.IOPSAt(ft), true
	}
	return fi, ft, baseI, baseT
}

// holdsFloor tells if a class gives a source class's floor, what floorOf gives: each value the class takes as a parameter within its maximum, or gives anyway by its baseline
// so a class that takes no performance from a StorageClass, like a regional persistent disk, holds only what its baseline gives
func holdsFloor(src, tt *capability.StorageTier, iops, thr int) bool {
	fi, ft, _, _ := floorOf(src, iops, thr)
	pf := tt.Performance
	var base capability.Performance
	if pf != nil {
		base = *pf
	}
	// in converts a throughput in the source class's unit to the class's, the same when either has no performance
	in := func(v int) int {
		if v > 0 && pf != nil && src != nil && src.Performance != nil {
			return convertThroughput(v, src.Performance, pf)
		}
		return v
	}
	// checking if the class is only sure of its baseline, like GKE's dynamic class on an E2 node
	if base.Dropped != "" {
		return fi <= base.BaseIOPS && in(ft) <= base.BaseThroughput
	}
	// checking if the throughput follows the IOPS, like io2's, if so the IOPS are the source's or the class's own, raised by fit in translate.go where the floor's throughput needs more
	if base.Throughput == "" && len(base.PerIOPS) > 0 {
		at := fi
		if at == 0 {
			at, _ = strconv.Atoi(tt.Class.Parameters[base.IOPS])
		}
		if need := base.IOPSFor(in(ft)); need > at && (base.MaxIOPS == 0 || need <= base.MaxIOPS) {
			at = need
		}
		base.BaseThroughput = base.ThroughputAt(at)
	}
	// checking each part of the floor, the class takes it or its baseline gives it, holds is above
	if fi > 0 && fi > base.BaseIOPS && !holds(src, tt, fi, 0) {
		return false
	}
	if ft > 0 && in(ft) > base.BaseThroughput && !holds(src, tt, 0, ft) {
		return false
	}
	return true
}

// redundantTier takes the source class's tier, the target's tier for it and the source's IOPS and throughput, and gives back the target's class that keeps disks in several zones, for source-floor
// nil when the mode isn't source-floor, the target's tier keeps each disk in one zone, or its redundant class gives less than the source's floor, then the zones are asked about, so no class is written below the source's
func (t *translator) redundantTier(src, tt *capability.StorageTier, iops, thr int) *capability.StorageTier {
	// checking if the redundant class's performance is documented, if not what it gives isn't known, so its never taken for the source's floor
	if t.mode != ModeSourceFloor || tt == nil || tt.Redundant == nil || tt.RedundantPerformance == nil {
		return nil
	}
	r := *tt
	r.Class, r.Performance = *tt.Redundant, tt.RedundantPerformance
	// what a node needs to attach the tier's zonal class isnt what the redundant class needs, so its note isnt carried onto it
	r.Attach = ""
	// invoking holdsFloor to check the class written, not the tier's main class the floor was checked on
	if !holdsFloor(src, &r, iops, thr) {
		return nil
	}
	return &r
}

// floorTier takes the tier a class maps to and the source's IOPS and throughput, and gives back the lowest tier from it up that holds them, for source-floor
// ok is false when no tier of the target holds them, then the tier is the one given
func (t *translator) floorTier(src, tt *capability.StorageTier, iops, thr int) (*capability.StorageTier, bool) {
	// invoking holdsFloor, above, so the source's baseline counts too, not only what it sets
	if holdsFloor(src, tt, iops, thr) {
		return tt, true
	}
	at := slices.Index(tierRank, tt.Tier)
	// checking if its not a ranked tier, like shared-file, if so theres nothing higher to raise it to
	if at < 0 {
		return tt, false
	}
	for _, name := range tierRank[at+1:] {
		if up := t.targetTier(name); up != nil && holdsFloor(src, up, iops, thr) {
			return up, true
		}
	}
	return tt, false
}

// targetExposure takes a load balancer's or Ingress's exposure on the source and the target's default, and gives back what target-defaults writes, with what it went by
// the target's default is written, except an internal one is never made public, a mode being a request, never proof
func (t *translator) targetExposure(feature, ref, exp, def string, o map[string]any) (string, string) {
	if def == "" || def == exp {
		return exp, t.tgt.Name + "'s default, the same as the source's"
	}
	// a mode is a request, never proof, so an internal one stays internal, with nothing asked
	if exp == "internal" {
		return exp, "internal on the source, which --mode target-defaults never makes public, though " + t.tgt.Name + "'s default is " + def
	}
	// a public load balancer made internal breaks every client outside the network, so each is named in the notes
	if exp == "external" && def == "internal" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is public on the source and internal on %s, its default, as --mode target-defaults asks. Clients outside %s's network can't reach it. If they need to, make it external in the target profile's objects", ref, t.tgt.Name, t.tgt.Name))
	}
	return def, t.tgt.Name + "'s default, as --mode target-defaults asks"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
