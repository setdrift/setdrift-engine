// what the modes target-defaults and source-floor change, for the settings a target profile leaves unsaid
// match is every translation before v0.5.0, and its code paths are the ones in translate.go, these only branch off them

package translate

import (
	"fmt"
	"slices"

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

// floorTier takes the tier a class maps to and the source's IOPS and throughput, and gives back the lowest tier from it up that holds them, for source-floor
// ok is false when no tier of the target holds them, then the tier is the one given
func (t *translator) floorTier(src, tt *capability.StorageTier, iops, thr int) (*capability.StorageTier, bool) {
	if holds(src, tt, iops, thr) {
		return tt, true
	}
	at := slices.Index(tierRank, tt.Tier)
	// checking if its not a ranked tier, like shared-file, if so theres nothing higher to raise it to
	if at < 0 {
		return tt, false
	}
	for _, name := range tierRank[at+1:] {
		if up := t.targetTier(name); up != nil && holds(src, up, iops, thr) {
			return up, true
		}
	}
	return tt, false
}

// targetExposure takes a load balancer's or Ingress's exposure on the source and the target's default, and gives back what target-defaults writes, with what it went by
// the target's default is written, except an internal one is never made public without asking: then the user decides, with no default
func (t *translator) targetExposure(feature, ref, exp, def string, o map[string]any) (string, string) {
	if def == "" || def == exp {
		return exp, t.tgt.Name + "'s default, the same as the source's"
	}
	if exp == "internal" {
		what := fmt.Sprintf("%s is internal on the source, and %s's default is %s. --mode target-defaults takes the target's defaults, but never makes an internal load balancer public without asking: choose internal or external for %s", ref, t.tgt.Name, def, t.tgt.Name)
		return t.decide(Decision{Feature: feature, What: what, Options: []string{Internal, External}, Basis: Fingerprint(o)}), "your decision"
	}
	// a public load balancer made internal breaks every client outside the network, so each is named in the notes
	if exp == "external" && def == "internal" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s is public on the source and internal on %s, its default, as --mode target-defaults asks. Clients outside %s's network can't reach it. If they need to, make it external in the target profile's objects", ref, t.tgt.Name, t.tgt.Name))
	}
	return def, t.tgt.Name + "'s default, as --mode target-defaults asks"
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
