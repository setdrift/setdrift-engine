// tests that a class the target profile's map keeps, or moves when its parameters can't be read, is asked about its zone redundancy, never kept or moved silently from disks in several zones

package translate

import (
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// lostFor tells if the translation lists a class's zone redundancy as lost
func lostFor(r *Result, cls string) bool {
	return slices.ContainsFunc(r.Lost, func(l Lost) bool { return strings.Contains(l.What, cls) && strings.Contains(l.What, "zone redundancy") })
}

// check that a claim naming managed-csi from a zoned AKS cluster, which the target profile's map keeps, is asked about its zone redundancy in match and source-floor, said lost in target-defaults, and keeps its class
func TestMapKeepZones(t *testing.T) {
	for _, to := range []platform.Distribution{platform.EKS, platform.GKE} {
		prof := profile(t, "target:\n  platform: "+string(to)+"\nmap:\n  storageClasses:\n    managed-csi: keep\n")
		for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
			src := zoned(mode)
			src.Profile = prof
			r := translateObjs(t, platform.AKS, to, nil, src, claimOf("managed-csi", "10Gi"))
			d := decisionFor(r, "zone-redundancy/managed-csi")
			if (mode == ModeTargetDefaults) != (d == nil) || (mode == ModeTargetDefaults) != lostFor(r, "managed-csi") || addedClass(r, "managed-csi") != nil {
				t.Errorf("%s %s: %+v %+v %+v", to, mode, r.Decisions, r.Lost, r.Added)
			}
			if p := patchFor(r, "PersistentVolumeClaim", "data"); p != nil && strings.Contains(opsText(p), "storageClassName") {
				t.Errorf("%s %s: the claim's class changed: %+v", to, mode, p)
			}
		}
		// a source outside availability zones kept one zone, so keep needs nothing asked
		src := Source{Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2", Profile: prof}
		if r := translateObjs(t, platform.AKS, to, nil, src, claimOf("managed-csi", "10Gi")); len(r.Decisions) != 0 || len(r.Lost) != 0 {
			t.Errorf("%s, no zones: %+v %+v", to, r.Decisions, r.Lost)
		}
	}
}

// check that a map entry keeping the source's default class has the target own a class by that name, so source-floor never adds one over it, and its zone redundancy is asked, or said lost in target-defaults
func TestMapKeepDefault(t *testing.T) {
	prof := profile(t, "target:\n  platform: gke\nmap:\n  storageClasses:\n    default: keep\n")
	for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
		src := zoned(mode)
		src.Profile = prof
		r := translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
		d := decisionFor(r, "zone-redundancy/default")
		if addedClass(r, "default") != nil || (mode == ModeTargetDefaults) != (d == nil) || (mode == ModeTargetDefaults) != lostFor(r, "default") {
			t.Errorf("%s: %+v %+v %+v", mode, r.Added, r.Decisions, r.Lost)
		}
	}
	// a claim naming default shares its decision with the template, which names the kept class too
	src := zoned(ModeSourceFloor)
	src.Profile = prof
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("default", "10Gi"), shopDB)
	p := patchFor(r, "StatefulSet", "db")
	if addedClass(r, "default") != nil || decisionFor(r, "zone-redundancy/default") == nil || p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=default") {
		t.Errorf("shared: %+v %+v %+v", r.Added, r.Decisions, p)
	}
}

// check that an exported class whose parameters conflict, so SetDrift can't read whether it kept its disks in several zones, is asked about its zone redundancy when the map moves it, or said lost in target-defaults
func TestMappedClassConflicting(t *testing.T) {
	cls := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS, skuname: Premium_ZRS}"
	prof := profile(t, "target:\n  platform: gke\nmap:\n  storageClasses:\n    fast: balanced\n")
	for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
		r := translateObjs(t, platform.AKS, platform.GKE, nil, Source{Mode: mode, Profile: prof}, cls, claimOf("fast", "10Gi"))
		d := decisionFor(r, "zone-redundancy/fast")
		if (mode == ModeTargetDefaults) != (d == nil) || (mode == ModeTargetDefaults) != lostFor(r, "fast") || (d != nil && !strings.Contains(d.What, "parameters that conflict")) {
			t.Errorf("%s: %+v %+v", mode, r.Decisions, r.Lost)
		}
		if p := patchFor(r, "PersistentVolumeClaim", "data"); p == nil || !strings.Contains(opsText(p), "storageClassName=balanced") {
			t.Errorf("%s: the claim doesn't move to balanced: %+v", mode, p)
		}
	}
	// parameters that agree need nothing asked
	ok := strings.Replace(cls, "skuname: Premium_ZRS", "skuname: Premium_LRS", 1)
	if r := translateObjs(t, platform.AKS, platform.GKE, nil, Source{Profile: prof}, ok, claimOf("fast", "10Gi")); decisionFor(r, "zone-redundancy/fast") != nil {
		t.Errorf("agreeing: %+v", r.Decisions)
	}
}

// check that a custom class the source's snapshot records marked default, with a parameter its kind of storage doesn't read like diskEncryptionSetID, isn't read as plain storage: its claims are asked about
func TestSourceDefaultUnknownParam(t *testing.T) {
	src := zoned(ModeMatch)
	src.StorageClasses = map[string]capability.StorageClass{"custom": {Provisioner: "disk.csi.azure.com", Parameters: map[string]string{"skuName": "Premium_LRS", "diskEncryptionSetID": "/subscriptions/x/resourceGroups/shop/providers/Microsoft.Compute/diskEncryptionSets/shop"}, Default: true}}
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, shopDB)
	if d := decisionFor(r, "claim-class/custom"); d == nil || !strings.Contains(d.What, "diskEncryptionSetID") {
		t.Errorf("%+v", r.Decisions)
	}
}

// check that claims naming no class follow the claims naming the source's default class to the target profile's class, when what the export holds of it moved them there without its zones asked
func TestDefaultZonesFollowsMoved(t *testing.T) {
	src := zoned(ModeMatch)
	src.Profile = profile(t, "target:\n  platform: gke\n  storage:\n    general-ssd: {class: balanced}\n")
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: default}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: StandardSSD_LRS}", claimOf("default", "10Gi"), shopDB)
	p := patchFor(r, "StatefulSet", "db")
	if p == nil || !strings.Contains(opsText(p), "/spec/volumeClaimTemplates/0/spec/storageClassName=balanced") {
		t.Errorf("%+v %+v %q", p, r.Decisions, r.Notes)
	}
}

// check that a claim naming a class the target profile's map keeps is never said as another platform's class to set by hand, in every mode, zoned or not, since the target has a class by the name
// and the zone decision and its answers name the target's own class, not a profile class the claims move to
func TestMapKeepWording(t *testing.T) {
	kept := "its claims keep the target's own class managed-csi, which the target profile's map keeps"
	for _, to := range []platform.Distribution{platform.EKS, platform.GKE} {
		prof := profile(t, "target:\n  platform: "+string(to)+"\nmap:\n  storageClasses:\n    managed-csi: keep\n")
		for _, mode := range []string{ModeMatch, ModeSourceFloor, ModeTargetDefaults} {
			for _, src := range []Source{zoned(mode), {Zones: 0, ZonesRead: true, KubernetesVersion: "v1.33.2", Mode: mode}} {
				src.Profile = prof
				r := translateObjs(t, platform.AKS, to, nil, src, claimOf("managed-csi", "10Gi"))
				if strings.Contains(notes(r), "by hand") || strings.Contains(notes(r), "move to") {
					t.Errorf("%s %s zones %d: %s", to, mode, src.Zones, notes(r))
				}
				if src.Zones == 0 {
					continue
				}
				// target-defaults says it, the others ask with it, and each answer says it too
				if mode == ModeTargetDefaults {
					if !strings.Contains(notes(r), kept) || !slices.ContainsFunc(r.Lost, func(l Lost) bool { return strings.Contains(l.Why, "the target's class managed-csi") }) {
						t.Errorf("%s %s: %s %+v", to, mode, notes(r), r.Lost)
					}
					continue
				}
				if d := decisionFor(r, "zone-redundancy/managed-csi"); d == nil || !strings.Contains(d.What, kept) {
					t.Errorf("%s %s: %+v", to, mode, r.Decisions)
				}
				multi := translateObjs(t, platform.AKS, to, answerZone(t, r, "zone-redundancy/managed-csi", MultiAZ), src, claimOf("managed-csi", "10Gi"))
				if !strings.Contains(notes(multi), "ZONE REDUNDANCY BY HAND") || !strings.Contains(notes(multi), kept) || !slices.ContainsFunc(multi.Lost, func(l Lost) bool { return strings.Contains(l.Why, "the target's class managed-csi") }) {
					t.Errorf("%s %s multi-az: %s %+v", to, mode, notes(multi), multi.Lost)
				}
				single := translateObjs(t, platform.AKS, to, answerZone(t, r, "zone-redundancy/managed-csi", SingleZone), src, claimOf("managed-csi", "10Gi"))
				if len(single.Lost) != 0 || !strings.Contains(notes(single), "may be kept in one zone by managed-csi, as decided") {
					t.Errorf("%s %s single-zone: %s %+v", to, mode, notes(single), single.Lost)
				}
			}
		}
	}
	// a map entry that moves the claims says they move, never that they keep the class
	prof := profile(t, "target:\n  platform: gke\nmap:\n  storageClasses:\n    managed-csi: balanced\n")
	src := zoned(ModeMatch)
	src.Profile = prof
	r := translateObjs(t, platform.AKS, platform.GKE, nil, src, claimOf("managed-csi", "10Gi"))
	if d := decisionFor(r, "zone-redundancy/managed-csi"); d == nil || strings.Contains(d.What, "keep the target's own class") || !strings.Contains(d.What, "its claims move to the target profile's class balanced") {
		t.Errorf("moved: %+v", r.Decisions)
	}
}

// check that each answer to a class whose parameters conflict is kept: multi-az lists the zone redundancy as lost and says it by hand, single-zone says it on the class and lists nothing
func TestMappedClassConflictingAnswers(t *testing.T) {
	cls := "apiVersion: storage.k8s.io/v1\nkind: StorageClass\nmetadata: {name: fast}\nprovisioner: disk.csi.azure.com\nparameters: {skuName: Premium_LRS, skuname: Premium_ZRS}"
	prof := profile(t, "target:\n  platform: gke\nmap:\n  storageClasses:\n    fast: balanced\n")
	for _, mode := range []string{ModeMatch, ModeSourceFloor} {
		src := Source{Mode: mode, Profile: prof}
		r := translateObjs(t, platform.AKS, platform.GKE, nil, src, cls, claimOf("fast", "10Gi"))
		multi := translateObjs(t, platform.AKS, platform.GKE, answerZone(t, r, "zone-redundancy/fast", MultiAZ), src, cls, claimOf("fast", "10Gi"))
		if !lostFor(multi, "fast") || !strings.Contains(notes(multi), "ZONE REDUNDANCY BY HAND: StorageClass fast may keep its disks in several zones, its parameters conflict") {
			t.Errorf("%s multi-az: %s %+v", mode, notes(multi), multi.Lost)
		}
		single := translateObjs(t, platform.AKS, platform.GKE, answerZone(t, r, "zone-redundancy/fast", SingleZone), src, cls, claimOf("fast", "10Gi"))
		p := patchFor(single, "StorageClass", "fast")
		if lostFor(single, "fast") || p == nil || !strings.Contains(strings.Join(p.Why, " "), "may be kept in one zone by balanced, as decided: the source's parameters conflict") {
			t.Errorf("%s single-zone: %+v %+v", mode, single.Lost, p)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
