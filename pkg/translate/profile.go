// applies a target profile's target part to a translation, its classes and registry take the place of the capability map's
// a class the profile names already exists on the target, so a source class of that tier is left out and its claims move to it

package translate

import (
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// withProfile takes the target's entry in the capability map and the profile, and gives back the entry with the profile's ingress classes in place of the map's
// the map's own entry is never changed, a copy is, since the map is shared by every translation
func withProfile(tgt *capability.Platform, prof *targetprofile.Profile) *capability.Platform {
	// checking if the profile names any ingress class, if not the map's entry is used as it is
	if prof == nil || prof.Target.Ingress == nil {
		return tgt
	}
	cp := *tgt
	in := prof.Target.Ingress
	// taking each class the profile names
	if in.ClassName != "" {
		cp.Translate.Ingress.ClassName = in.ClassName
	}
	if in.InternalClass != "" {
		cp.Translate.Ingress.InternalClass = in.InternalClass
	}
	if in.ExternalClass != "" {
		cp.Translate.Ingress.ExternalClass = in.ExternalClass
	}
	return &cp
}

// profileClass takes a storage tier and gives back the class the profile names for it, empty when there's no profile or it names none
func (t *translator) profileClass(tier string) string {
	if t.profile == nil {
		return ""
	}
	return t.profile.Target.Storage[tier].Class
}

// useProfileClass takes a source StorageClass's patch, its ref, the target tier worked out for it, the source tier, its parameters and performance
// when the profile names a class for that tier it leaves the source class out, records where its claims move, and says what the profile's class doesnt carry, and tells it did
func (t *translator) useProfileClass(p *Patch, ref string, tt, src *capability.StorageTier, params map[string]string, iops, thr int) bool {
	cls := t.profileClass(tt.Tier)
	// checking if the profile names a class for the tier, if not the class is rewritten as without a profile
	if cls == "" {
		return false
	}
	p.Delete = true
	t.classTo[p.Name] = cls
	p.Why = append(p.Why, fmt.Sprintf("left out: the target profile's %s class is %s, which the target already has, so this class's claims move to it", tt.Tier, cls))
	// checking if the source set its own performance, if so its said the profile's class decides it now
	if iops > 0 || thr > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s's performance (%s) isn't carried: its claims move to the target profile's class %s, which sets the performance on %s", ref, perfWords(iops, thr), cls, t.tgt.Name))
	}
	// checking if the source keeps its disks in several zones, if so its said loudly, as without a profile
	if v, ok := zoneValue(src, params); ok {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("ZONE REDUNDANCY LOST: %s keeps its disks in several zones (%s), and its claims move to the target profile's class %s, which SetDrift can't see into. Check %s keeps disks in several zones, or replicate the data yourself", ref, v, cls, cls))
		t.r.Lost = append(t.r.Lost, Lost{What: ref + "'s zone redundancy", Why: fmt.Sprintf("%s disks are kept in several zones, and the profile's class %s may not be", v, cls), ToDo: "Check the class, or replicate the data across zones"})
	}
	return true
}

// perfWords writes IOPS and throughput for people, like 6000 IOPS and 250 MB/s
func perfWords(iops, thr int) string {
	var ws []string
	if iops > 0 {
		ws = append(ws, strconv.Itoa(iops)+" IOPS")
	}
	if thr > 0 {
		ws = append(ws, strconv.Itoa(thr)+" MB/s")
	}
	return strings.Join(ws, " and ")
}

// moveClaims takes the export's objects and points each claim of a left-out source class at the profile's class, a PersistentVolumeClaim's and a StatefulSet's claim templates
func (t *translator) moveClaims(objs []*unstructured.Unstructured) {
	// checking if any class was replaced, if not theres nothing to move
	if len(t.classTo) == 0 {
		return
	}
	for _, o := range objs {
		switch o.GetKind() {
		case "PersistentVolumeClaim":
			from, _, _ := unstructured.NestedString(o.Object, "spec", "storageClassName")
			// checking if its class was replaced, if so it moves
			if to, ok := t.classTo[from]; ok {
				p := &t.r.Patches[t.patchOf(o)]
				p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/storageClassName", Value: to})
				p.Why = append(p.Why, fmt.Sprintf("its class %s moves to the target profile's %s", from, to))
			}
		case "StatefulSet":
			tpls, _, _ := unstructured.NestedSlice(o.Object, "spec", "volumeClaimTemplates")
			for i, tpl := range tpls {
				from, _, _ := unstructured.NestedString(tpl.(map[string]any), "spec", "storageClassName")
				// checking if the template's class was replaced, if so it moves
				if to, ok := t.classTo[from]; ok {
					p := &t.r.Patches[t.patchOf(o)]
					p.Ops = append(p.Ops, Op{Op: "replace", Path: fmt.Sprintf("/spec/volumeClaimTemplates/%d/spec/storageClassName", i), Value: to})
					p.Why = append(p.Why, fmt.Sprintf("its claim template's class %s moves to the target profile's %s", from, to))
				}
			}
		}
	}
}

// profileRegistry gives back the profile's registry, empty when there's no profile or it names none
func profileRegistry(r *Result) string {
	if r.Profile == nil {
		return ""
	}
	return r.Profile.Target.Registry
}

// imageEntries takes the images to copy and the target's registry, and gives back kustomize's images entries that point the Pods at the copies
func imageEntries(imgs []Image, registry string) []map[string]any {
	var out []map[string]any
	seen := map[string]bool{}
	for _, img := range imgs {
		name := img.Host + "/" + img.Repo
		// checking if the repository has an entry already, one per repository covers every tag
		if seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, map[string]any{"name": name, "newName": registry + "/" + img.Repo})
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
