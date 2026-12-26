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
	// checking if the profile names a class for the tier and the map doesnt keep this class, if not the class is rewritten as without a profile
	if cls == "" || t.keepClass[p.Name] {
		return false
	}
	// checking if the profile requires the class, if so the claims it moves can't be changed by an object exception
	if t.profile.Target.Storage[tt.Tier].Required {
		t.requiredBy[p.Name] = fmt.Sprintf("target.storage.%s requires %s", tt.Tier, cls)
	}
	// invoking moveClass to leave it out and move its claims, its defined in mapping.go
	t.moveClass(p, ref, cls, fmt.Sprintf("left out: the target profile's %s class is %s, which the target already has, so this class's claims move to it", tt.Tier, cls), src, params, iops, thr)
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

// moveClaims takes the export's objects and points each claim of a left-out source class at the profile's class, a PersistentVolumeClaim's, a StatefulSet's claim templates and a Pod spec's ephemeral volumes
func (t *translator) moveClaims(objs []*unstructured.Unstructured) {
	// checking if any class was replaced, if not theres nothing to move
	if len(t.classTo) == 0 {
		return
	}
	for _, o := range objs {
		// invoking moveEphemeral for the claim templates of the Pod spec's ephemeral volumes, its defined below
		t.moveEphemeral(o)
		switch o.GetKind() {
		case "PersistentVolumeClaim":
			from, _, _ := unstructured.NestedString(o.Object, "spec", "storageClassName")
			// checking if its class was replaced, if so it moves
			if to, ok := t.classTo[from]; ok {
				p := &t.r.Patches[t.patchOf(o)]
				p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/storageClassName", Value: to})
				p.Why = append(p.Why, fmt.Sprintf("its class %s moves to the target profile's %s", from, to))
				if why, ok := t.requiredBy[from]; ok {
					t.require(p, "/spec/storageClassName", why)
				}
			}
		case "StatefulSet":
			tpls, _, _ := unstructured.NestedSlice(o.Object, "spec", "volumeClaimTemplates")
			for i, tpl := range tpls {
				from, _, _ := unstructured.NestedString(tpl.(map[string]any), "spec", "storageClassName")
				// checking if the template's class was replaced, if so it moves
				if to, ok := t.classTo[from]; ok {
					p := &t.r.Patches[t.patchOf(o)]
					path := fmt.Sprintf("/spec/volumeClaimTemplates/%d/spec/storageClassName", i)
					p.Ops = append(p.Ops, Op{Op: "replace", Path: path, Value: to})
					p.Why = append(p.Why, fmt.Sprintf("its claim template's class %s moves to the target profile's %s", from, to))
					if why, ok := t.requiredBy[from]; ok {
						t.require(p, path, why)
					}
				}
			}
		}
	}
}

// moveEphemeral takes an object and points the claim template of each of its Pod spec's ephemeral volumes of a left-out source class at the profile's class
func (t *translator) moveEphemeral(o *unstructured.Unstructured) {
	// invoking podSpecPath for where the kind keeps its Pod spec, its defined in placement.go
	base, ok := podSpecPath(o.GetKind())
	if !ok {
		return
	}
	vols, _, _ := unstructured.NestedSlice(o.Object, append(append([]string{}, base...), "volumes")...)
	for i, v := range vols {
		vm, _ := v.(map[string]any)
		from, _, _ := unstructured.NestedString(vm, "ephemeral", "volumeClaimTemplate", "spec", "storageClassName")
		// checking if the template's class was replaced, if so it moves
		if to, ok := t.classTo[from]; ok {
			p := &t.r.Patches[t.patchOf(o)]
			path := fmt.Sprintf("%s/volumes/%d/ephemeral/volumeClaimTemplate/spec/storageClassName", pointer(base), i)
			p.Ops = append(p.Ops, Op{Op: "replace", Path: path, Value: to})
			name, _ := vm["name"].(string)
			p.Why = append(p.Why, fmt.Sprintf("its ephemeral volume %s's class %s moves to the target profile's %s", name, from, to))
			if why, ok := t.requiredBy[from]; ok {
				t.require(p, path, why)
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

// profileRegistries gives back the profile's map of source registries, nil when there's no profile
func profileRegistries(r *Result) map[string]string {
	if r.Profile == nil {
		return nil
	}
	return r.Profile.Map.Registries
}

// imageEntries takes the images to copy and the target profile's registry, and gives back kustomize's images entries that point the Pods at the copies
// an image with no registry to go to, neither its own nor the profile's, gets no entry, RESTORE.md has the user add it
func imageEntries(imgs []Image, registry string) []map[string]any {
	var out []map[string]any
	seen := map[string]bool{}
	for _, img := range imgs {
		name := img.Host + "/" + img.Repo
		to := img.dest(registry)
		// checking if the repository has an entry already, one per repository covers every tag, and if it has somewhere to go
		if seen[name] || to == "" {
			continue
		}
		seen[name] = true
		out = append(out, map[string]any{"name": name, "newName": to + "/" + img.destRepo()})
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
