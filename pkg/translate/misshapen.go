// the misshapen inputs: what in a source is broken or hides something, where a value picked silently could be wrong, gets a decision instead

package translate

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// claim is one claim of the export, a PersistentVolumeClaim, one of a StatefulSet's claim templates, or an ephemeral volume's claim template in a Pod spec
type claim struct {
	// o is the object holding it, path the JSON pointer of its spec
	o    *unstructured.Unstructured
	path string
	// name is namespace/name, namespace/statefulset/template for a template, or namespace/kind/workload/volume for an ephemeral volume, the kind lowercased, like shop/deployment/web/scratch
	name string
	spec map[string]any
	// ephemeral is true for an ephemeral volume's claim template, which lives and goes with its workload, so it's never left out on its own
	ephemeral bool
}

// class gives back the StorageClass the claim names, empty when it names none
func (c claim) class() string {
	s, _ := c.spec["storageClassName"].(string)
	return s
}

// shared tells if the claim asks to be mounted by pods on several nodes, ReadWriteMany
func (c claim) shared() bool {
	modes, _, _ := unstructured.NestedStringSlice(c.spec, "accessModes")
	return slices.Contains(modes, "ReadWriteMany")
}

// what names the claim for people, like the claim shop/data or StatefulSet shop/db's claim template data
func (c claim) what() string {
	if c.ephemeral {
		return fmt.Sprintf("%s %s's ephemeral volume %s", c.o.GetKind(), qualified(c.o), c.name[strings.LastIndex(c.name, "/")+1:])
	}
	if c.o.GetKind() == "StatefulSet" {
		return fmt.Sprintf("StatefulSet %s's claim template %s", qualified(c.o), c.name[strings.LastIndex(c.name, "/")+1:])
	}
	return "the claim " + c.name
}

// claimsOf takes the export's objects and gives back their claims, PersistentVolumeClaims, StatefulSets' claim templates and Pod specs' ephemeral volumes, in the objects' order
func claimsOf(objs []*unstructured.Unstructured) []claim {
	var out []claim
	for _, o := range objs {
		switch o.GetKind() {
		case "PersistentVolumeClaim":
			spec, _, _ := unstructured.NestedMap(o.Object, "spec")
			out = append(out, claim{o: o, path: "/spec", name: qualified(o), spec: spec})
		case "StatefulSet":
			tpls, _, _ := unstructured.NestedSlice(o.Object, "spec", "volumeClaimTemplates")
			for i, tpl := range tpls {
				m, _ := tpl.(map[string]any)
				spec, _ := m["spec"].(map[string]any)
				name, _, _ := unstructured.NestedString(m, "metadata", "name")
				out = append(out, claim{o: o, path: fmt.Sprintf("/spec/volumeClaimTemplates/%d/spec", i), name: qualified(o) + "/" + name, spec: spec})
			}
		}
		// invoking podSpecPath for where the kind keeps its Pod spec, its defined in placement.go
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		vols, _, _ := unstructured.NestedSlice(o.Object, append(append([]string{}, base...), "volumes")...)
		for i, v := range vols {
			m, _ := v.(map[string]any)
			spec, ok, _ := unstructured.NestedMap(m, "ephemeral", "volumeClaimTemplate", "spec")
			// checking if its an ephemeral volume, if not its no claim
			if !ok {
				continue
			}
			name, _ := m["name"].(string)
			out = append(out, claim{o: o, path: fmt.Sprintf("%s/volumes/%d/ephemeral/volumeClaimTemplate/spec", pointer(base), i), name: o.GetNamespace() + "/" + strings.ToLower(o.GetKind()) + "/" + o.GetName() + "/" + name, spec: spec, ephemeral: true})
		}
	}
	return out
}

// leaveOutClaim leaves a claim out of the translation, a template's StatefulSet with it, since a StatefulSet can't run without its templates
// an ephemeral volume is never left out, that would take its whole workload out, so the decisions don't offer it
func (t *translator) leaveOutClaim(c claim, why string) {
	if c.ephemeral {
		return
	}
	p := &t.r.Patches[t.patchOf(c.o)]
	p.Delete = true
	p.Why = append(p.Why, "left out, as decided: "+why)
}

// exportClasses takes the export's objects and gives back its StorageClasses by name
func exportClasses(objs []*unstructured.Unstructured) map[string]*unstructured.Unstructured {
	out := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		if o.GetKind() == "StorageClass" && strings.HasPrefix(o.GetAPIVersion(), "storage.k8s.io/") {
			out[o.GetName()] = o
		}
	}
	return out
}

// missingClasses takes the export's objects and its claims, and has each class a claim names that the export doesn't hold answered by the profile's map or decided
// SetDrift can't tell the kind of storage of a class it can't read, and on the target a claim whose class doesn't exist stays Pending
func (t *translator) missingClasses(objs []*unstructured.Unstructured, claims []claim) {
	have := exportClasses(objs)
	byClass := map[string][]claim{}
	for _, c := range claims {
		// checking if the claim names a class the export holds, or none, if so theres nothing missing
		if cls := c.class(); cls != "" && have[cls] == nil {
			byClass[cls] = append(byClass[cls], c)
		}
	}
	for _, cls := range slices.Sorted(maps.Keys(byClass)) {
		cs := byClass[cls]
		// checking if the profile's map names the class, if so it answers: keep has the claims keep it, a class name moves them to it
		// invoking mapZones for a source built-in with a zoned form, whose zone redundancy is asked, its defined below, and one the source's snapshot records in another form is asked about below
		// a kept class is the target's own class by the name, which SetDrift can't see into either, so its zones are asked the same way
		if to, ok := t.mapClass(cls); ok {
			into := to
			if to == targetprofile.Keep {
				into = cls
			}
			if t.mapZones(cls, into) {
				if to != targetprofile.Keep {
					t.classTo[cls] = to
				}
				continue
			}
		}
		var names, ephemeral []string
		var eph []claim
		for _, c := range cs {
			names = append(names, c.what())
			if c.ephemeral {
				ephemeral = append(ephemeral, c.what())
				eph = append(eph, c)
			}
		}
		// invoking builtinClass for a class a platform is known to have by that name, its defined below
		if t.builtinClass(cls, names, cs) {
			continue
		}
		what := fmt.Sprintf("%s %s StorageClass %s, which isn't in the export, so SetDrift can't tell what kind of storage it is, and on %s a claim whose class doesn't exist stays Pending. Name its %s class in the target profile's map.storageClasses (keep, if %s has a class by that name), keep the claims as they are with keep-source and create the class on %s yourself, or leave the claims out",
			strings.Join(names, ", "), text.Word(len(cs), "names", "name"), cls, t.tgt.Name, t.tgt.Name, t.tgt.Name, t.tgt.Name)
		opts := []string{KeepSource, LeaveOut}
		// checking if ephemeral volumes name it, if so theyre never left out, that would take their workloads out, and with only those leave-out isn't offered
		if len(ephemeral) == len(cs) {
			what = strings.TrimSuffix(what, ", or leave the claims out") + text.Word(len(eph), ". An ephemeral volume isn't left out, since that would leave out its workload", ". Ephemeral volumes aren't left out, since that would leave out their workloads")
			opts = []string{KeepSource}
		} else if len(ephemeral) > 0 {
			what += fmt.Sprintf(". leave-out doesn't leave out %s, since that would leave out %s, and %s naming %s", strings.Join(ephemeral, ", "), text.Word(len(eph), "its workload", "their workloads"), text.Word(len(eph), "it keeps", "they keep"), cls)
		}
		switch t.decide(Decision{Feature: "claim-class/" + cls, What: what, Options: opts, Basis: Fingerprint([]any{cls, names})}) {
		case LeaveOut:
			for _, c := range cs {
				t.leaveOutClaim(c, fmt.Sprintf("its StorageClass %s isn't in the export", cls))
			}
			// the ephemeral volumes whose workload is still in, one left out with a claim template's StatefulSet needs nothing said
			var kept []string
			for _, c := range eph {
				if !t.r.Patches[t.patchOf(c.o)].Delete {
					kept = append(kept, c.what())
				}
			}
			if len(kept) > 0 {
				n := len(kept)
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s StorageClass %s, which isn't in the export, and %s left out with the claims, since that would leave out %s. Create a class by that name on %s before applying, or %s stay Pending",
					strings.Join(kept, ", "), text.Word(n, "names", "name"), cls, text.Word(n, "isn't", "aren't"), text.Word(n, "its workload", "their workloads"), t.tgt.Name, text.Word(n, "its pods", "their pods")))
			}
		case KeepSource:
			// checking which wait for the class, the claims, the ephemeral volumes' pods, or both
			pending := "the claims"
			switch {
			case len(eph) == len(cs):
				pending = text.Word(len(eph), "its pods", "their pods")
			case len(eph) > 0:
				pending = "the claims and the ephemeral volumes' pods"
			}
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s %s StorageClass %s, kept as decided. Create a class by that name on %s before applying, or %s stay Pending",
				strings.Join(names, ", "), text.Word(len(cs), "names", "name"), cls, t.tgt.Name, pending))
		}
	}
}

// mapClass takes a class and gives back where the target profile's map.storageClasses moves its claims, keep or a class name, telling if it names it, and marks the entry used
func (t *translator) mapClass(cls string) (string, bool) {
	if t.profile == nil {
		return "", false
	}
	to, ok := t.profile.Map.StorageClasses[cls]
	if ok {
		t.used["storageClasses/"+cls] = true
	}
	return to, ok
}

// mapZones takes a class the export doesn't hold and the target profile's class its map moves the claims to, the class itself for keep, and when its a source built-in with a zoned form, like AKS's managed-csi, has its zone redundancy kept or decided, telling if the claims move
// the profile's class is one SetDrift can't see into, so a class that kept its disks in several zones, or may have, is asked about, and one the source's snapshot records in another form doesn't move, its claims are asked about as any other
func (t *translator) mapZones(cls, to string) bool {
	owner, b := t.m.BuiltinClass(cls, t.from)
	if b == nil || owner != t.from || b.Zoned == nil {
		return true
	}
	// invoking builtinForm for the form of the class the source had, its defined below
	f := t.builtinForm(cls, owner, b)
	if f.other {
		return false
	}
	if f.zoned {
		zp := &Patch{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass", Name: cls}
		// invoking zonesInto to decide what the profile's class, or the target's own one it keeps, keeps, its defined in mapping.go
		t.zonesInto(zp, "StorageClass "+cls, to, f.zone, map[string]any{"name": cls, "provisioner": b.Class.Provisioner, "parameters": f.params, "zone": f.zone, "to": to}, to == cls)
		for _, w := range zp.Why {
			t.r.Notes = append(t.r.Notes, "StorageClass "+cls+": "+w)
		}
	}
	return true
}

// builtinClass takes a class claims name that the export doesn't hold, and the claims for people, and answers for it when a platform is known to have a class by that name, telling if it did
// a class the target's clusters come with needs nothing, another platform's is written as the target's class of the same kind of storage, keeping its name so claims need no change
// cs are the claims, which leave-out leaves out when the class's smallest claim is under the target class's smallest size
func (t *translator) builtinClass(cls string, names []string, cs []claim) bool {
	// invoking BuiltinClass for the platform that has a class by this name, its defined in pkg/capability/capability.go
	owner, b := t.m.BuiltinClass(cls, t.from)
	if b == nil {
		return false
	}
	claimed := fmt.Sprintf("%s %s StorageClass %s, which isn't in the export", strings.Join(names, ", "), text.Word(len(names), "names", "name"), cls)
	// invoking builtinForm for the form of the class the source had, like AKS's ZRS disks on a zoned cluster, its defined below
	f := t.builtinForm(cls, owner, b)
	// checking if the source's snapshot records a class by the name that isn't the built-in, another driver or other parameters, if so the claims are asked about
	if f.other {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. The source's snapshot records StorageClass %s as %s, which isn't %s's %s (%s), so the claims are asked about, not read as that class",
			claimed, cls, classText(f.recorded), t.m.For(owner).Name, cls, classText(b.Class)))
		return false
	}
	params, zone, zoned := f.params, f.zone, f.zoned
	zc := map[string]any{"name": cls, "provisioner": b.Class.Provisioner, "parameters": params, "zone": zone}
	// checking if its the target's own and its clusters come with it, if so the claims bind as they are
	if owner == t.to && b.OnCluster {
		// checking if the target's clusters come with it only from a Kubernetes version, if so its said, an older cluster doesn't have it
		if b.Since != "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. %s clusters come with it from Kubernetes %s. On an older one create it before applying, or the claims stay Pending", claimed, t.tgt.Name, b.Since))
		}
		// checking if the source kept its disks in several zones, or may have, if so its decided what the target's class keeps, builtinZones is in translate.go
		if zoned {
			zp := &Patch{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass", Name: cls}
			t.builtinZones(zp, "StorageClass "+cls, zc, zone, b)
			for _, w := range zp.Why {
				t.r.Notes = append(t.r.Notes, "StorageClass "+cls+": "+w)
			}
		}
		return true
	}
	// checking if the built-in's driver and parameters are documented, if not the claims are asked about, nothing is guessed
	if !b.Known() {
		return false
	}
	src := t.m.For(owner)
	// invoking tierOf to recognize the class's kind of storage, and targetTier for the target's class of it, theyre defined in translate.go
	tier, srcTier := t.tierOf(b.Class.Provisioner, params)
	tt := t.targetTier(tier)
	if tt == nil {
		return false
	}
	// checking if the mode takes the target's defaults, if so its default class is written, defaultTier is in modes.go
	if t.mode == ModeTargetDefaults {
		if d, _ := t.defaultTier(tt); d != nil {
			tt = d
		}
	}
	// checking if a claim of the class asks for less than the target class gives, if so its fallback is written, like gp3 for claims under st1's 125 GiB
	if smallest, ok := t.claimMin[cls]; ok {
		// invoking fallbackFor, its defined in translate.go
		tt, _ = t.fallbackFor(tt, smallest)
	}
	known := fmt.Sprintf("%s is %s's %s class (%s)", cls, src.Name, tier, classText(capability.StorageClass{Provisioner: b.Class.Provisioner, Parameters: params}))
	// checking if its zoned form was assumed, if so its said as an assumption, not a fact
	if f.assumed {
		known = fmt.Sprintf("%s is %s's %s class (%s, taken to be %s, its form on a cluster in availability zones from Kubernetes %s, since the export doesn't say the source's zones or version; %s otherwise)",
			cls, src.Name, tier, b.Class.Provisioner, formatParams(params), b.Zoned.From, formatParams(b.Class.Parameters))
	}
	// checking if the source kept its disks in several zones, or may have, if so the target keeps them in several only under source-floor with a redundant class, else its decided, zoneRedundancy is in translate.go
	// invoking redundantTier for the target's class that keeps them in several and gives the source's floor, its defined in modes.go, its IOPS and throughput are the floor, else its baseline
	var keepZones bool
	iops, thr, _ := perfOf(srcTier, params)
	// checking if the mode keeps the source's floor, if so the class holds it, or the claims are asked about, floorTier is in modes.go
	if t.mode == ModeSourceFloor {
		up, ok := t.floorTier(srcTier, tt, iops, thr)
		if !ok {
			return false
		}
		tt = up
	}
	if r := t.redundantTier(srcTier, tt, iops, thr); zoned && r != nil {
		keepZones, tt = true, r
	}
	// invoking profileClass for the class the profile names for the tier, which the claims move to, the target already has it, its defined in profile.go
	pc := t.profileClass(tt.Tier)
	// checking if the tier's disks need nodes most clusters don't have, like Hyperdisk Extreme's, if so its never added without asking, the claims are asked about
	if pc == "" && tt.Needs != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. %s, which on %s is the %s class, and %s, so it isn't added without asking and the claims are asked about", claimed, known, t.tgt.Name, tt.Tier, tt.Needs))
		return false
	}
	// checking if the target has a class by the name, one the profile names for another tier, or the overlay adds one already, if so its never written over, the claims are asked about
	// t.added guards against reordering: builtinClass runs once per class today, but a class something earlier writes must never be written twice
	if pc == "" && (t.targetOwn(cls) || t.added(cls)) {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. %s, but the target already has a class named %s, one the target profile names, or the translation adds one, so it isn't written over and the claims are asked about", claimed, known, cls))
		return false
	}
	zp := &Patch{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass", Name: cls}
	switch {
	// checking if the source kept its disks in several zones, or may have, and the claims move to the profile's class, if so its asked, SetDrift can't see into it, profileZones is in mapping.go
	case zoned && pc != "":
		t.profileZones(zp, "StorageClass "+cls, pc, zone, zc)
	// checking if the target keeps them in one zone, if so its decided, zoneRedundancy is in translate.go
	case zoned && !keepZones:
		t.zoneRedundancy(zp, "StorageClass "+cls, zc, zone, tt)
	}
	for _, w := range zp.Why {
		t.r.Notes = append(t.r.Notes, "StorageClass "+cls+": "+w)
	}
	// checking if the profile names a class for the tier, if so the claims move to it
	if pc != "" {
		t.classTo[cls] = pc
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. %s, so the claims move to the target profile's %s class %s", claimed, known, tt.Tier, pc))
		return true
	}
	// invoking minSizeClaims for the choice a claim under the target class's smallest size needs, its defined below
	if t.minSizeClaims(cls, claimed, tt, cs) {
		return true
	}
	// invoking ownProvisioner for the target variant's driver, its defined in variant.go
	prov, _ := t.ownProvisioner(tt.Class.Provisioner)
	written := map[string]any{}
	for k, v := range tt.Class.Parameters {
		written[k] = v
	}
	// invoking builtinPerf to carry the source class's IOPS and throughput and compare what each side gives at the claims' sizes, as a class in the export is, its defined below
	why, out := t.builtinPerf(cls, srcTier, tt, capability.StorageClass{Provisioner: b.Class.Provisioner, Parameters: params}, &src.Translate, written)
	if out {
		for _, c := range cs {
			t.leaveOutClaim(c, fmt.Sprintf("its StorageClass %s gives less on %s than the source's, or SetDrift can't say it doesn't, as decided", cls, t.tgt.Name))
		}
		// checking if ephemeral volumes name it, if so the class is still written, leaving them out would leave out their workloads
		if !slices.ContainsFunc(cs, func(c claim) bool { return c.ephemeral }) {
			return true
		}
	}
	// invoking costNote, perNodeNote, attachNote and sizeNote for what the class written costs above its baseline, shares with the node's other disks, needs of the node, and a source disk that went by its size, theyre defined in translate.go
	t.costNote("StorageClass "+cls, tt, written)
	t.perNodeNote("StorageClass "+cls, tt)
	t.attachNote("StorageClass "+cls, tt)
	t.sizeNote("StorageClass "+cls, srcTier, params)
	t.addClass(cls, prov, written)
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. %s, so the translation adds a StorageClass %s for %s's class of that kind (%s, %s), and the claims bind. Leave it out if the cluster already has a class by that name",
		claimed, known, cls, t.tgt.Name, prov, formatParams(stringParams(written))))
	if len(why) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("StorageClass %s: %s", cls, strings.Join(why, "; ")))
	}
	// checking if the class has values to fill in, like EFS's file system ID, if so its said
	if strings.Contains(fmt.Sprint(tt.Class.Parameters), "<") {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("StorageClass %s: fill in the values in angle brackets in the overlay's kustomization.yaml before applying", cls))
	}
	return true
}

// builtinPerf takes a built-in class claims name, its tier on the source and the target, its class, the source platform's map and the parameters the target class is written with,
// and does what the class path does for a class in the export: carry sets the source class's IOPS and throughput, its own baseline where it sets none, and sizeFloor asks when the target gives less at a claim's size, or it can't say
// under --mode target-defaults nothing carries, and what the target's default class may give less of is a Lost row
// why gives the reasons, and out is true when leave-out was decided
func (t *translator) builtinPerf(cls string, st, tt *capability.StorageTier, b capability.StorageClass, srcTr *capability.Translate, params map[string]any) (why []string, out bool) {
	if st == nil {
		return nil, false
	}
	ref := "StorageClass " + cls
	var cut []string
	// target-defaults carries nothing of the source's, so only sizeFloor's Lost row is left
	if t.mode != ModeTargetDefaults {
		iops, thr, _ := perfOf(st, b.Parameters)
		why, cut = t.carry(ref, st, tt, b.Parameters, params, iops, thr, t.classClaims(t.claimGi[cls]), false, ownBaseline(st, gives(srcTr, st, b.Parameters, 0, false)))
	}
	why, out = t.sizeFloor(&Patch{Kind: "StorageClass", Name: cls}, ref, b, true, srcTr, st, tt, b.Parameters, params, why, cut)
	return why, out
}

// minSizeClaims takes a class the translation writes for claims that name it, and when its smallest claim is under the target class's smallest size with no fallback, like Hyperdisk Balanced's 4 GiB,
// has the user choose, with no default, as the cloud refuses those claims: as-is writes the class, and you make them larger, leave-out leaves the claims out, an ephemeral volume's aside, since that would leave out its workload
// done is true when every claim is left out, so the class isn't written
func (t *translator) minSizeClaims(cls, claimed string, tt *capability.StorageTier, cs []claim) bool {
	smallest, ok := t.claimMin[cls]
	if !ok || tt.MinSizeGi == 0 || smallest >= tt.MinSizeGi {
		return false
	}
	kinds := map[bool]int{}
	for _, c := range cs {
		kinds[c.ephemeral]++
	}
	opts := []string{AsIs, LeaveOut}
	if kinds[false] == 0 {
		opts = []string{AsIs}
	}
	class := fmt.Sprint(tt.Class.Parameters[tt.Parameter])
	what := fmt.Sprintf("%s, and the translation writes it as %s's %s class, %s, which starts at %d GiB, under a claim of %d GiB, so %s refuses the claims under it and they stay Pending. as-is writes the class, and you make those claims %d GiB or larger", claimed, t.tgt.Name, tt.Tier, class, tt.MinSizeGi, smallest, t.tgt.Name, tt.MinSizeGi)
	if len(opts) > 1 {
		what += "; leave-out leaves the claims out"
	}
	switch t.decide(Decision{Feature: "storage-min-size/" + cls, What: what, Options: opts, Basis: Fingerprint([]any{cls, smallest, class})}) {
	case LeaveOut:
		for _, c := range cs {
			t.leaveOutClaim(c, fmt.Sprintf("its StorageClass %s is written as %s, which starts at %d GiB, as decided", cls, class, tt.MinSizeGi))
		}
		return kinds[true] == 0
	case AsIs:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("StorageClass %s is written as %s, as decided: make its claims under %d GiB larger before applying, or they stay Pending", cls, class, tt.MinSizeGi))
	}
	return false
}

// addClass adds a StorageClass of the name, driver and parameters to the overlay
func (t *translator) addClass(name, prov string, params map[string]any) {
	t.r.Added = append(t.r.Added, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
		"metadata":          map[string]any{"name": name},
		"provisioner":       prov,
		"parameters":        params,
		"volumeBindingMode": "WaitForFirstConsumer",
		"reclaimPolicy":     "Delete",
	}})
}

// builtinForm takes a class's name, the built-in class's platform and the class, and gives back the form the source's class had
// the source's snapshot's profile records its StorageClasses, so a class it records is read as it was: the built-in in either of its forms, its driver and parameters exactly,
// and any other, another driver, a setting like networkAccessPolicy or diskEncryptionSetID, or a SKU SetDrift doesn't know, isn't the built-in, so its asked about, never read as one zone
// otherwise a built-in with a zoned form, like AKS's managed-csi, is that form on a source whose nodes ran in availability zones from its Kubernetes version on
// when the export doesn't say the zones or the version, its zoned form is assumed with the zone redundancy said to be unknown, so its asked about, never dropped as one zone
func (t *translator) builtinForm(cls string, owner platform.Distribution, b *capability.BuiltinClass) classForm {
	// checking if the source's snapshot records the class, if so its driver and parameters are what it was
	if rc, ok := t.srcClasses[cls]; ok {
		zp := b.ZonedParameters()
		if rc.Provisioner != b.Class.Provisioner || (!capability.SameParams(rc.Parameters, b.Class.Parameters) && (zp == nil || !capability.SameParams(rc.Parameters, zp))) {
			return classForm{other: true, recorded: rc}
		}
		_, st := t.tierOf(rc.Provisioner, rc.Parameters)
		v, redundant := zoneValue(st, rc.Parameters)
		return classForm{params: rc.Parameters, zone: v, zoned: redundant}
	}
	params := b.Class.Parameters
	zp := b.ZonedParameters()
	if owner != t.from || zp == nil {
		return classForm{params: params}
	}
	_, srcTier := t.tierOf(b.Class.Provisioner, zp)
	v, redundant := zoneValue(srcTier, zp)
	if !redundant {
		return classForm{params: params}
	}
	ver := minorVersion(t.kubeVersion)
	switch {
	// checking if the nodes ran in no availability zone, or the version is before the zoned form, if so its the class as it is everywhere
	case t.zonesRead && t.zones == 0, ver != "" && minorBefore(ver, b.Zoned.From):
		return classForm{params: params}
	case t.zonesRead && ver != "":
		return classForm{params: zp, zone: v, zoned: true}
	}
	return classForm{params: zp, zone: fmt.Sprintf("%s on a cluster in availability zones from Kubernetes %s, %s otherwise, and the export doesn't say the source's zones or version", v, b.Zoned.From, formatParams(params)), zoned: true, assumed: true}
}

// classForm is the form a built-in class had on the source
type classForm struct {
	// params are its parameters, zone the zone redundancy it kept, and zoned whether it kept its disks in several zones or may have
	params map[string]string
	zone   string
	zoned  bool
	// assumed means its zoned form is taken without the export saying the source's zones or version
	assumed bool
	// other means the source's snapshot records a class by the name with another driver or other parameters, recorded, so its not the built-in
	other    bool
	recorded capability.StorageClass
	// why is set when the class is read but none can be written for it
	why string
	// several are the classes the source's snapshot records marked default when its more than one, so which served a claim isn't known
	several []string
}

// classText takes a StorageClass's driver and parameters and gives them back as text, like disk.csi.azure.com, skuName=StandardSSD_LRS, or the driver with no parameters
func classText(c capability.StorageClass) string {
	if len(c.Parameters) == 0 {
		return cmp.Or(c.Provisioner, "no driver") + " with no parameters"
	}
	return cmp.Or(c.Provisioner, "no driver") + ", " + formatParams(c.Parameters)
}

// minorBefore tells if a major.minor Kubernetes version is before another, like 1.28 before 1.29
func minorBefore(v, than string) bool {
	var a, b, c, d int
	if _, err := fmt.Sscanf(v, "%d.%d", &a, &b); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(than, "%d.%d", &c, &d); err != nil {
		return false
	}
	return a < c || (a == c && b < d)
}

// noClassClaims takes the export's objects and its claims, and gives back the claims the source's default class served and what each is, none when the export holds a class marked default, which stays the default, its own patch says so
// a claim is served by it when it names no class, isnt left out, and wasnt given a class above, like a shared one moved to the shared-file class
func (t *translator) noClassClaims(objs []*unstructured.Unstructured, claims []claim) ([]claim, []string) {
	for _, o := range exportClasses(objs) {
		if o.GetAnnotations()[defaultClassAnnotation] == "true" {
			return nil, nil
		}
	}
	var cs []claim
	var names []string
	for _, c := range claims {
		p := t.r.Patches[t.patchOf(c.o)]
		if c.class() == "" && !p.Delete && !slices.ContainsFunc(p.Ops, func(op Op) bool { return op.Path == c.path+"/storageClassName" }) {
			cs, names = append(cs, c), append(names, c.what())
		}
	}
	return cs, names
}

// defaultZones takes the export's objects and its claims, and when the source's default class kept its disks in several zones, or may have, like AKS's default on a zoned cluster from 1.29, has the claims that name no class keep them or decided
// the source's default class is the one its snapshot records marked default, else the platform's, and one SetDrift can't read is asked about, the way a claim naming a class the export doesn't hold is
// those claims get the target's default class, so like a claim naming the class, source-floor writes the target's redundant class under the source class's name and names it on them, where the target has one and no class of its own by that name,
// target-defaults takes the target's default and says what's lost, and the others ask. On the source's own platform the claims get its default class, which may be in one zone, so its asked the same way
func (t *translator) defaultZones(objs []*unstructured.Unstructured, claims []claim) {
	src := t.m.For(t.from)
	if src == nil || src.Translate.DefaultClass == nil {
		return
	}
	dc := src.Translate.DefaultClass
	builtin := cmp.Or(dc.Marked, dc.Name)
	owner, b := t.m.BuiltinClass(builtin, t.from)
	// the zones matter where the platform's default class has a zoned form, the floor under source-floor on every source
	floor := t.mode == ModeSourceFloor && t.from != t.to
	if !floor && (b == nil || owner != t.from || b.Zoned == nil) {
		return
	}
	cs, names := t.noClassClaims(objs, claims)
	// checking if which class served them is known, the one the snapshot records marked default, else the platform's
	known := b != nil && owner == t.from || slices.ContainsFunc(slices.Collect(maps.Values(t.srcClasses)), func(c capability.StorageClass) bool { return c.Default })
	if len(cs) == 0 || !known {
		return
	}
	// invoking sourceDefault for the class the source marked default and the form it had, its defined below
	name, prov, f := t.sourceDefault(builtin, owner, b)
	served := fmt.Sprintf("%s %s no StorageClass, so the source's default class %s served %s", strings.Join(names, ", "), text.Word(len(names), "names", "name"), name, text.Word(len(names), "it", "them"))
	// checking if the source's snapshot records the class in a form SetDrift can't read, if so the claims are asked about, its defined below
	if f.other {
		t.unreadDefault(cs, names, name, served, f)
		return
	}
	if !f.zoned {
		if floor {
			t.defaultFloor(objs, cs, names, name, prov, served, f)
		}
		return
	}
	ref := "StorageClass " + name
	// checking if a claim naming the class has its zone redundancy decided already, or said lost, if so that answer is the class's, and these claims share it
	if slices.ContainsFunc(t.r.Decisions, func(d Decision) bool { return d.Feature == "zone-redundancy/"+name }) || t.lostZones(ref) {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, and what's decided for %s's zone redundancy answers for them too", served, ref))
		// checking if the claims naming the class move to the target profile's class, if so these follow them, else they name the class the translation adds
		// a class the profile's map keeps is the target's own by the name, which the claims naming it bind to, so these name it too
		if to := t.classTo[name]; to != "" {
			t.nameClass(cs, to, "the target profile's class the claims naming "+name+" move to")
		} else if t.profile != nil && t.profile.Map.StorageClasses[name] == targetprofile.Keep {
			t.nameClass(cs, name, "the target's own class the target profile's map keeps")
		} else if t.added(name) {
			t.nameClass(cs, name, t.addedWhy(name))
		}
		return
	}
	// checking if the target profile moves the class's claims to its own class, by a claim naming it or its map, if so these follow them and its zones are decided, SetDrift can't see into it
	to := t.classTo[name]
	if m, ok := t.mapClass(name); to == "" && ok && m != targetprofile.Keep {
		to = m
	}
	if to != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, which kept its disks in several zones (%s), so the claims move to the target profile's class %s", served, f.zone, to))
		t.nameClass(cs, to, "the target profile's class for "+name)
		t.defaultProfileZones(cs, name, served, to, f)
		return
	}
	zc := map[string]any{"name": name, "provisioner": prov, "parameters": f.params, "zone": f.zone, "claims": names}
	zp := &Patch{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass", Name: name}
	tierName, srcTier := t.tierOf(prov, f.params)
	tt := t.targetTier(cmp.Or(tierName, "general-ssd"))
	iops, thr, _ := perfOf(srcTier, f.params)
	switch {
	// checking if its a translation within the platform, if so the claims get its default class, builtinZones is in translate.go
	case t.to == t.from:
		_, tb := t.m.BuiltinClass(builtin, t.to)
		t.builtinZones(zp, ref, zc, f.zone, tb)
	// checking if source-floor keeps the disks in several zones, the target has a redundant class, if so the claims get a class that keeps them, its defined below
	// invoking redundantTier for the target's class that keeps them in several and gives the source's floor, its defined in modes.go, the default class's IOPS and throughput are the floor, else its baseline
	case t.redundantTier(srcTier, tt, iops, thr) != nil && t.keepDefaultZones(objs, cs, name, served, f, srcTier, tt):
		return
	default:
		if floor {
			t.defaultFloor(objs, cs, names, name, prov, served, f)
		}
		t.zoneRedundancy(zp, ref+", the source's default class", zc, f.zone, tt)
	}
	for _, w := range zp.Why {
		t.r.Notes = append(t.r.Notes, served+": "+w)
	}
}

// sourceDefault takes the platform's default class, its built-in, and gives back the class the source marked default, its driver and the form it had
// the class the source's snapshot records marked default is it, read as the built-in when its one, else read by its driver and parameters, and the platform's when none is recorded marked
// one SetDrift can't read, several marked, a driver it doesn't know or a parameter its kind of storage doesn't read, is other, so its asked about, never read as one zone
func (t *translator) sourceDefault(builtin string, owner platform.Distribution, b *capability.BuiltinClass) (string, string, classForm) {
	var marked []string
	for _, n := range slices.Sorted(maps.Keys(t.srcClasses)) {
		if t.srcClasses[n].Default {
			marked = append(marked, n)
		}
	}
	switch {
	case len(marked) == 0:
		// invoking builtinForm for the form of the platform's default class the source had, its defined above
		return builtin, b.Class.Provisioner, t.builtinForm(builtin, owner, b)
	case len(marked) > 1:
		return strings.Join(marked, " or "), "", classForm{other: true, several: marked}
	}
	name, rc := marked[0], t.srcClasses[marked[0]]
	// checking if its a built-in of the source's, if so its read as one, in either of its forms
	if o, mb := t.m.BuiltinClass(name, t.from); mb != nil && o == t.from {
		return name, mb.Class.Provisioner, t.builtinForm(name, o, mb)
	}
	_, st := t.tierOf(rc.Provisioner, rc.Parameters)
	// checking if its driver is one SetDrift knows and it sets nothing its kind of storage doesn't read, if not its other
	if st == nil || slices.ContainsFunc(slices.Collect(maps.Keys(rc.Parameters)), func(k string) bool { return !sourceKnows(st, k) }) {
		return name, rc.Provisioner, classForm{other: true, recorded: rc}
	}
	v, zoned := zoneValue(st, rc.Parameters)
	return name, rc.Provisioner, classForm{params: rc.Parameters, zone: v, zoned: zoned}
}

// unreadDefault takes claims that name no class, the source's default class, which the source's snapshot records in a form SetDrift can't read, and has them decided the way a claim naming a class the export doesn't hold is
// what it kept, like disks in several zones, isn't known, and the claims get the target's default class. target-defaults takes it and says what may be lost, the others ask with no default, and a claim naming the class shares its answer
func (t *translator) unreadDefault(cs []claim, names []string, name, served string, f classForm) {
	recorded, key := fmt.Sprintf("The source's snapshot records StorageClass %s as %s, which SetDrift can't read", name, classText(f.recorded)), name
	if len(f.several) > 0 {
		recorded = fmt.Sprintf("The source's snapshot records StorageClasses %s all marked default, so which served them isn't known", strings.Join(f.several, ", "))
		key = strings.Join(f.several, ",")
	}
	feature := "claim-class/" + key
	unknown := fmt.Sprintf("%s. %s, so what it kept, like disks in several zones, isn't known, and on %s the claims get its default class", served, recorded, t.tgt.Name)
	// checking if its read but no class can be written for it, if so thats why
	if f.why != "" {
		unknown = fmt.Sprintf("%s. %s, so on %s the claims get its default class", served, f.why, t.tgt.Name)
	}
	// checking if a claim naming the class has it decided already, if so that answer is the class's, and these claims share it
	if i := slices.IndexFunc(t.r.Decisions, func(d Decision) bool { return d.Feature == feature }); i >= 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, and the decision %s answers for them too", unknown, feature))
		if d := t.r.Decisions[i]; !d.Waiting() && d.choice() == LeaveOut {
			for _, c := range cs {
				t.leaveOutClaim(c, fmt.Sprintf("the source's default class %s can't be read", name))
			}
		}
		return
	}
	if t.mode == ModeTargetDefaults {
		t.r.Notes = append(t.r.Notes, unknown+", as --mode target-defaults asks")
		t.r.Lost = append(t.r.Lost, Lost{What: shellmd.TextCell("StorageClass "+name) + ", the source's default class", Why: fmt.Sprintf("%s %s %s's default class, and what the source's kept, like disks in several zones, isn't known", shellmd.TextCell(strings.Join(names, ", ")), text.Word(len(names), "gets", "get"), t.tgt.Name),
			ToDo: fmt.Sprintf("Check that %s's default class keeps what the claims need, like disks in several zones", t.tgt.Name)})
		return
	}
	what := unknown + ". keep-source keeps the claims as they are, naming no class, so they get it, or leave the claims out"
	opts := []string{KeepSource, LeaveOut}
	// checking if only ephemeral volumes name no class, if so theyre never left out, that would take their workloads out
	if !slices.ContainsFunc(cs, func(c claim) bool { return !c.ephemeral }) {
		what = strings.TrimSuffix(what, ", or leave the claims out") + ". Ephemeral volumes aren't left out, since that would leave out their workloads"
		opts = []string{KeepSource}
	}
	switch t.decide(Decision{Feature: feature, What: what, Options: opts, Basis: Fingerprint([]any{name, classText(f.recorded), names})}) {
	case LeaveOut:
		for _, c := range cs {
			t.leaveOutClaim(c, fmt.Sprintf("the source's default class %s can't be read", name))
		}
	case KeepSource:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, kept as decided", unknown))
	}
}

// keepDefaultZones takes claims that name no class, the source's default class and its form, and the target's tier for it, which has a redundant class, and for source-floor gives the claims a class that keeps their disks in several zones, telling if it did
// a class the target profile marks default, or names for the tier, is the target's and serves them, one the overlay adds already is named on them,
// else the target's redundant class is written under the source class's name, never over a class the target has by it or the export holds, which are asked about
func (t *translator) keepDefaultZones(objs []*unstructured.Unstructured, cs []claim, name, served string, f classForm, src, tt *capability.StorageTier) bool {
	// checking if the profile marks a block tier's class the default, if so the target has it and it serves the claims, as for a claim naming the class
	if t.profile != nil {
		for _, tier := range slices.Sorted(maps.Keys(t.profile.Target.Storage)) {
			if st := t.profile.Target.Storage[tier]; st.Default && st.Class != "" && tier != "shared-file" {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, which kept its disks in several zones (%s), so the target profile's default class %s serves them", served, f.zone, st.Class))
				t.defaultProfileZones(cs, name, served, st.Class, f)
				return true
			}
		}
	}
	// checking if the profile names a class for the tier, if so the claims name it, the target already has it
	if pc := t.profileClass(tt.Tier); pc != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, which kept its disks in several zones (%s), so the claims move to the target profile's %s class %s", served, f.zone, tt.Tier, pc))
		t.nameClass(cs, pc, fmt.Sprintf("the target profile's %s class", tt.Tier))
		t.defaultProfileZones(cs, name, served, pc, f)
		return true
	}
	// checking if the overlay adds a class by the name already, for a claim naming it, if so the claims name it too
	if t.added(name) {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, and the claims name the StorageClass %s the translation adds", served, name))
		t.nameClass(cs, name, t.addedWhy(name))
		return true
	}
	// checking if the target has a class of its own by the name, or the export holds one, which the overlay mustn't write over or write twice, if so its asked
	if t.targetOwn(name) || exportClasses(objs)[name] != nil {
		return false
	}
	prov, _ := t.ownProvisioner(tt.Redundant.Provisioner)
	written := map[string]any{}
	for k, v := range tt.Redundant.Parameters {
		written[k] = v
	}
	// invoking fit and sizeNote for what the class's baseline is and what went by size, theyre defined in translate.go
	t.fit("StorageClass "+name, src, &capability.StorageTier{Tier: tt.Tier, Performance: tt.RedundantPerformance}, written, 0, 0)
	t.sizeNote("StorageClass "+name, src, f.params)
	t.addClass(name, prov, written)
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, which kept its disks in several zones (%s). As --mode source-floor asks, the translation adds a StorageClass %s for %s's class that keeps them in several (%s), and the claims name it",
		served, f.zone, name, t.tgt.Name, classText(capability.StorageClass{Provisioner: prov, Parameters: tt.Redundant.Parameters})))
	t.nameClass(cs, name, t.addedWhy(name))
	return true
}

// defaultFloor takes claims that name no class and the source's default class, and for source-floor, when the target's default class gives less than the source's floor, names a class that holds it on them
// a profile's default class is the target's and serves them, and where no class can be written the claims are asked about
func (t *translator) defaultFloor(objs []*unstructured.Unstructured, cs []claim, names []string, name, from, served string, f classForm) {
	tier, src := t.tierOf(from, f.params)
	iops, thr, _ := perfOf(src, f.params)
	fi, ft, _, _ := floorOf(src, iops, thr)
	read := len(unreadable(src, f.params)) == 0
	dc := t.tgt.Translate.DefaultClass
	// checking if theres no floor, or the target's default class gives it, holdsFloor is in modes.go
	if read && (fi == 0 && ft == 0 || dc != nil && dc.Performance != nil && holdsFloor(src, &capability.StorageTier{Performance: dc.Performance}, iops, thr)) {
		return
	}
	if t.profile != nil {
		for n, st := range t.profile.Target.Storage {
			if st.Default && st.Class != "" && n != "shared-file" {
				return
			}
		}
	}
	// checking if the claims naming the class move by the profile's map or its class for the tier, or it keeps the target's own, if so these follow them
	to := t.classTo[name]
	if m, ok := t.mapClass(name); to == "" && ok {
		if to = m; m == targetprofile.Keep {
			to = name
		}
	}
	if to != "" {
		t.nameClass(cs, to, "the target profile's class for "+name)
		return
	}
	tt := t.targetTier(tier)
	ok := read && tt != nil
	if ok {
		tt, ok = t.floorTier(src, tt, iops, thr)
	}
	// checking if the profile names a class for the tier, or the overlay adds one by the name already, if so the claims name it
	switch {
	case ok && t.profileClass(tt.Tier) != "":
		t.nameClass(cs, t.profileClass(tt.Tier), fmt.Sprintf("the target profile's %s class", tt.Tier))
	case t.added(name):
		t.nameClass(cs, name, t.addedWhy(name))
	case !ok || t.targetOwn(name) || exportClasses(objs)[name] != nil:
		f.why = fmt.Sprintf("The source's default class %s had more than %s's default class gives, and no class is written for it", name, t.tgt.Name)
		t.unreadDefault(cs, names, name, served, f)
	// checking if the tier's disks need nodes most clusters don't have, like Hyperdisk Extreme's, if so its never added without asking
	case tt.Needs != "":
		f.why = fmt.Sprintf("The source's default class %s had more than %s's default class gives, which only its %s class holds, and %s, so no class is written for it without asking", name, t.tgt.Name, tt.Tier, tt.Needs)
		t.unreadDefault(cs, names, name, served, f)
	default:
		prov, _ := t.ownProvisioner(tt.Class.Provisioner)
		written := map[string]any{}
		for k, v := range tt.Class.Parameters {
			written[k] = v
		}
		// carry sets what the source class sets, its own baseline is carryBase's on this path, and what fit can't make every claim take sizeFit says
		why, _ := t.carry("StorageClass "+name, src, tt, f.params, written, iops, thr, t.classClaims(t.claimGi[name]), false, false)
		why = append(why, t.carryBase(src, tt, written, iops, thr)...)
		t.costNote("StorageClass "+name, tt, written)
		t.fit("StorageClass "+name, src, tt, written, iops, thr)
		t.sizeFit("StorageClass "+name, "", tt, written)
		t.attachNote("StorageClass "+name, tt)
		t.sizeNote("StorageClass "+name, src, f.params)
		t.addClass(name, prov, written)
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s, and %s's default class gives less than it did. As --mode source-floor asks, the translation adds a StorageClass %s (%s), and the claims name it", served, t.tgt.Name, name, classText(capability.StorageClass{Provisioner: prov, Parameters: stringParams(written)})))
		for _, w := range why {
			t.r.Notes = append(t.r.Notes, "StorageClass "+name+": "+w)
		}
		t.nameClass(cs, name, t.addedWhy(name))
	}
}

// defaultProfileZones takes claims that name no class, the source's default class, which kept its disks in several zones, and the target profile's class that serves them, and has the user choose, SetDrift can't see into it
func (t *translator) defaultProfileZones(cs []claim, name, served, cls string, f classForm) {
	zp := &Patch{Group: "storage.k8s.io", Version: "v1", Kind: "StorageClass", Name: name}
	var names []string
	for _, c := range cs {
		names = append(names, c.what())
	}
	// invoking profileZones to ask, its defined in mapping.go
	t.profileZones(zp, "StorageClass "+name+", the source's default class", cls, f.zone, []any{name, f.params, cls, names})
	for _, w := range zp.Why {
		t.r.Notes = append(t.r.Notes, served+": "+w)
	}
}

// added tells if the translation adds a StorageClass by the name
func (t *translator) added(name string) bool {
	return slices.ContainsFunc(t.r.Added, func(o *unstructured.Unstructured) bool { return o.GetKind() == "StorageClass" && o.GetName() == name })
}

// addedWhy takes a StorageClass the translation adds and says what it is for a claim naming it, that it keeps disks in several zones only when its driver and parameters do
func (t *translator) addedWhy(name string) string {
	i := slices.IndexFunc(t.r.Added, func(o *unstructured.Unstructured) bool { return o.GetKind() == "StorageClass" && o.GetName() == name })
	if i < 0 {
		return "the source's default class"
	}
	prov, _, _ := unstructured.NestedString(t.r.Added[i].Object, "provisioner")
	params := map[string]string{}
	pm, _, _ := unstructured.NestedMap(t.r.Added[i].Object, "parameters")
	for k, v := range pm {
		params[k] = fmt.Sprint(v)
	}
	_, st := t.tierOf(prov, params)
	c := classText(capability.StorageClass{Provisioner: prov, Parameters: params})
	// checking if the class keeps its disks in several zones, zoneValue is in translate.go
	if _, zoned := zoneValue(st, params); zoned {
		return fmt.Sprintf("the source's default class, which the translation adds as %s's %s, so its disks stay in several zones", t.tgt.Name, c)
	}
	return fmt.Sprintf("the source's default class, which the translation adds as %s's %s", t.tgt.Name, c)
}

// lostZones tells if the translation says a class's zone redundancy is lost already, for a claim naming it, by the class's ref
func (t *translator) lostZones(ref string) bool {
	return slices.ContainsFunc(t.r.Lost, func(l Lost) bool { return l.What == shellmd.TextCell(ref)+"'s zone redundancy" })
}

// targetOwn tells if the target has a class of its own by the name, one its clusters come with, one the target profile names, or one its map keeps, which the overlay mustn't write over
func (t *translator) targetOwn(name string) bool {
	if t.profile != nil && slices.ContainsFunc(slices.Collect(maps.Values(t.profile.Target.Storage)), func(st targetprofile.StorageTier) bool { return st.Class == name }) {
		return true
	}
	// checking if the profile's map keeps the class, if so the target has one by the name, and StorageClass parameters can't be changed once its made
	if t.profile != nil && t.profile.Map.StorageClasses[name] == targetprofile.Keep {
		return true
	}
	owner, b := t.m.BuiltinClass(name, t.to)
	return b != nil && owner == t.to && b.OnCluster
}

// nameClass takes claims that name no class, a class and what it is, and has each name it
func (t *translator) nameClass(cs []claim, name, what string) {
	for _, c := range cs {
		p := &t.r.Patches[t.patchOf(c.o)]
		p.Ops = append(p.Ops, Op{Op: "add", Path: c.path + "/storageClassName", Value: name})
		p.Why = append(p.Why, fmt.Sprintf("%s names StorageClass %s, %s", c.what(), name, what))
	}
}

// defaultClass takes the export's objects and its claims, and on a target whose clusters come with no default StorageClass, like EKS, gives the claims that name no class one
// without it they stay Pending, the class the source marked default is kept as the default, a profile's default class serves them, or a profile's class is named to mark
// the target's default tier is written as a default class only when the target profile says the cluster has none, otherwise its decided:
// a cluster that has a default already would take the overlay's, the newest default, for every other claim that names no class
func (t *translator) defaultClass(objs []*unstructured.Unstructured, claims []claim) {
	if !t.variant.NoDefaultClass {
		return
	}
	// invoking noClassClaims for the claims the default class serves, its defined below
	_, names := t.noClassClaims(objs, claims)
	if len(names) == 0 {
		return
	}
	claimed := fmt.Sprintf("%s %s no StorageClass, and %s clusters come with no default class", strings.Join(names, ", "), text.Word(len(names), "names", "name"), t.tgt.Name)
	if t.profile != nil {
		// checking if the profile marks a block tier's class the default, if so the target has it and it serves the claims
		for _, tier := range slices.Sorted(maps.Keys(t.profile.Target.Storage)) {
			if st := t.profile.Target.Storage[tier]; st.Default && st.Class != "" && tier != "shared-file" {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the target profile's default class %s serves them", claimed, st.Class))
				return
			}
		}
		// checking if the profile names the target's general-ssd class, if so it exists on the cluster and only needs marking default
		if cls := t.profile.Target.Storage["general-ssd"].Class; cls != "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: mark the profile's class %s the default before applying, kubectl annotate storageclass %s %s=true, or the claims stay Pending", claimed, cls, cls, defaultClassAnnotation))
			return
		}
	}
	// invoking targetTier for the target's default disk tier, its defined in translate.go
	tier := t.targetTier("general-ssd")
	if tier == nil {
		return
	}
	// invoking ownProvisioner for the target variant's driver, its defined in variant.go
	prov, _ := t.ownProvisioner(tier.Class.Provisioner)
	params := map[string]any{}
	for k, v := range tier.Class.Parameters {
		params[k] = v
	}
	why := "as the target profile says the cluster has none (target.noDefaultClass)"
	// checking if the profile says the cluster has no default class, if not its decided, a default the overlay adds would take other teams' claims too
	if t.profile == nil || !t.profile.Target.NoDefaultClass {
		what := fmt.Sprintf("%s. add-default adds the StorageClass %s (%s, %s) marked the default, so they bind. On a cluster that already has a default class, Kubernetes then gives this one, the newest default, to every new claim that names no class, other teams' too. "+
			"as-is leaves them to the cluster's own default class, and with none they stay Pending. Set target.noDefaultClass: true in the target profile, or mark the target's default class in target.storage, to answer for every translation",
			claimed, tier.Tier, prov, formatParams(stringParams(params)))
		switch t.decide(Decision{Feature: DefaultClassFeature, What: what, Options: []string{AddDefault, AsIs}, Basis: Fingerprint(names)}) {
		case AddDefault:
			why = "as decided"
		case AsIs:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: they're left to the cluster's own default class, as decided, and stay Pending if it has none", claimed))
			return
		default:
			// undecided, the translation stops for it
			return
		}
	}
	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
		"metadata":          map[string]any{"name": tier.Tier, "annotations": map[string]any{defaultClassAnnotation: "true"}},
		"provisioner":       prov,
		"parameters":        params,
		"volumeBindingMode": "WaitForFirstConsumer",
		"reclaimPolicy":     "Delete",
	}}
	t.r.Added = append(t.r.Added, sc)
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the translation adds the StorageClass %s (%s, %s), marked the default, so they bind, %s", claimed, tier.Tier, prov, formatParams(stringParams(params)), why))
	t.attachNote("StorageClass "+tier.Tier, tier)
}

// stringParams takes a class's parameters and gives them back as strings, for formatParams
func stringParams(params map[string]any) map[string]string {
	out := map[string]string{}
	for k, v := range params {
		out[k] = fmt.Sprint(v)
	}
	return out
}

// sharedClass gives back the target profile's class for the shared-file tier, empty when it names none
func (t *translator) sharedClass() string {
	if t.profile == nil {
		return ""
	}
	return t.profile.Target.Storage["shared-file"].Class
}

// sharedClaims takes the export's objects and its claims, and has each shared claim the target would give a disk decided
// a disk attaches to one node at a time, so a shared claim on one binds, and pods on other nodes can't mount it
func (t *translator) sharedClaims(objs []*unstructured.Unstructured, claims []claim) {
	have := exportClasses(objs)
	to := t.sharedClass()
	for _, c := range claims {
		cls := c.class()
		// checking if the claim is shared and its class isnt left out or missing, those were decided already
		if !c.shared() || (cls != "" && have[cls] == nil) || (cls != "" && t.decided("storage/"+cls) == LeaveOut) {
			continue
		}
		var what string
		var opts []string
		def := ""
		if cls == "" {
			// checking if the profile makes its shared-file class the default, if so the claim gets shared storage as it is
			if to != "" && t.profile.Target.Storage["shared-file"].Default {
				continue
			}
			what = fmt.Sprintf("%s is shared (ReadWriteMany) and names no class, so the source's default class served it, and %s's default class gives disks, which attach to one node at a time", c.what(), t.tgt.Name)
			opts = []string{LeaveOut}
			// checking if the profile names a shared-file class, if so its the default
			if to != "" {
				opts = []string{SharedFile, LeaveOut}
				def = SharedFile
			}
		} else {
			o := have[cls]
			prov, params := classParams(o.Object)
			tier, _ := t.tierOf(prov, params)
			// checking if its a class SetDrift doesnt recognize, or already shared storage, if so theres nothing to decide
			if tier == "" || tier == "shared-file" {
				continue
			}
			what = fmt.Sprintf("%s is shared (ReadWriteMany) on StorageClass %s, a %s disk class, and a disk attaches to one node at a time: on %s pods on other nodes can't mount it", c.what(), cls, tier, t.tgt.Name)
			opts = []string{AsIs, LeaveOut}
			if to != "" {
				opts = []string{SharedFile, AsIs, LeaveOut}
			}
		}
		// checking if theres no shared-file class to offer, if so the decision says how to get one
		if to == "" {
			what += fmt.Sprintf(". Name %s's shared-file class in the target profile's target.storage to move it there", t.tgt.Name)
		}
		// checking if its an ephemeral volume, if so leave-out isn't offered, it would leave out its workload, and as-is keeps it as it is
		if c.ephemeral {
			opts = slices.DeleteFunc(opts, func(o string) bool { return o == LeaveOut })
			if !slices.Contains(opts, AsIs) {
				opts = append(opts, AsIs)
			}
			// checking if as-is is all thats on offer, if so its the default, with shared-file on offer the run still asks
			if def == "" && len(opts) == 1 {
				def = AsIs
			}
			what += ". An ephemeral volume isn't left out, since that would leave out its workload"
		}
		switch t.decide(Decision{Feature: "shared-claim/" + c.name, What: what, Options: opts, Default: def, Basis: Fingerprint(c.spec)}) {
		case SharedFile:
			p := &t.r.Patches[t.patchOf(c.o)]
			p.Ops = append(p.Ops, Op{Op: "add", Path: c.path + "/storageClassName", Value: to})
			p.Why = append(p.Why, fmt.Sprintf("%s moves to the target profile's shared-file class %s%s, so pods on several nodes can mount it", c.what(), to, t.decidedHow("shared-claim/"+c.name)))
		case AsIs:
			p := &t.r.Patches[t.patchOf(c.o)]
			// checking if it names no class, if so it keeps the default class
			if cls == "" {
				p.Why = append(p.Why, fmt.Sprintf("%s keeps the default class%s, though its disks attach to one node at a time", c.what(), t.decidedHow("shared-claim/"+c.name)))
			} else {
				p.Why = append(p.Why, fmt.Sprintf("%s keeps StorageClass %s%s, though its disks attach to one node at a time", c.what(), cls, t.decidedHow("shared-claim/"+c.name)))
			}
		case LeaveOut:
			t.leaveOutClaim(c, c.what()+" is shared, and "+t.tgt.Name+" would give it a disk")
		}
	}
}

// untracedIdentities takes the export's objects, and has each ServiceAccount a workload runs as that may use the source's cloud with no trace in the manifests decided
// GKE grants a role to a ServiceAccount's principal itself, with no annotation, which only an export that read the cloud (--cloud) sees, so its asked either way: unseen, or seen and naming roles no other cluster can use
// EKS gives one a role through a Pod Identity association, which names the ServiceAccount in AWS, not in the cluster, so its asked in every mode when the export didnt read AWS and the Pod Identity Agent may have run
// an association --cloud read is the identity decision's, podIdentityOf in translate.go
func (t *translator) untracedIdentities(objs []*unstructured.Unstructured, cloudRead bool) {
	hidden := map[platform.Distribution]string{platform.GKE: "names no Google service account, and the export didn't read Google Cloud, so a role GKE grants it directly can't be seen"}
	// invoking podIdentityAgentMayRun, its defined in translate.go
	if t.podIdentityAgentMayRun() {
		hidden[platform.EKS] = "names no IAM role, and the export didn't read AWS, so an EKS Pod Identity association for it can't be seen"
	}
	why, ok := hidden[t.from]
	// checking if the target is the same cloud, or the source hides nothing and --cloud read nothing to ask about, if so a grant is seen or still works
	if t.to == t.from || (cloudRead && len(t.direct) == 0) || (!cloudRead && !ok) {
		return
	}
	accounts := map[string]*unstructured.Unstructured{}
	for _, o := range objs {
		if o.GetKind() == "ServiceAccount" && o.GetAPIVersion() == "v1" {
			accounts[qualified(o)] = o
		}
	}
	runs := map[string][]string{}
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		sa, _, _ := unstructured.NestedString(o.Object, append(append([]string{}, base...), "serviceAccountName")...)
		// checking if its the namespace's default ServiceAccount, its passed over: a grant to it would give every pod of the namespace the role
		if sa == "" || sa == "default" {
			continue
		}
		key := o.GetNamespace() + "/" + sa
		runs[key] = append(runs[key], o.GetKind()+" "+qualified(o))
	}
	for _, key := range slices.Sorted(maps.Keys(runs)) {
		o := accounts[key]
		// checking if the export doesnt hold it, or the profile's map answers for it, an identity, keep or none, or an EKS Pod Identity association was seen for it, which identity decides on, if so theres nothing hidden
		if _, assoc := t.podIdentity[key]; o == nil || t.used["identities/"+key] || assoc {
			continue
		}
		// checking if it names a cloud identity with an annotation, if so its traced
		if slices.ContainsFunc(slices.Collect(maps.Keys(o.GetAnnotations())), func(k string) bool { return len(t.m.ServiceAccountAnnotationOwners(k)) > 0 }) {
			continue
		}
		runsText := strings.Join(runs[key], ", ") + " " + text.Word(len(runs[key]), "runs", "run")
		what := fmt.Sprintf("ServiceAccount %s, which %s as, %s: on %s it would have none. Give it its %s identity in the target profile's map.identities, or export again with --cloud to see its roles, or choose none if it uses no %s API",
			key, runsText, why, t.tgt.Name, t.tgt.Name, clouds(t.m, []platform.Distribution{t.from}))
		// checking if --cloud read the source, if so only roles Google Cloud grants it directly are asked about, by name
		if cloudRead {
			ns, _, _ := strings.Cut(key, "/")
			roles := append(slices.Clone(t.direct[key]), t.direct[ns+"/*"]...)
			if len(roles) == 0 {
				continue
			}
			// https://cloud.google.com/kubernetes-engine/docs/concepts/workload-identity read 2026-12-29: the grant names the ServiceAccount's principal in the project's GKE workload identity pool
			what = fmt.Sprintf("ServiceAccount %s, which %s as, is granted %s on Google Cloud to its own principal, which --cloud read. That principal is in the project's GKE workload identity pool, which a cluster outside GKE can't use, so on %s it would have none. Give it its %s identity in the target profile's map.identities, or choose none if it uses no Google Cloud API",
				key, runsText, strings.Join(roles, ", "), t.tgt.Name, t.tgt.Name)
		}
		if t.decide(Decision{Feature: "identity-trace/" + key, What: what, Options: []string{NoIdentity}, Basis: Fingerprint(o.Object)}) == NoIdentity {
			p := &t.r.Patches[t.patchOf(o)]
			p.Why = append(p.Why, fmt.Sprintf("uses no %s identity, as decided", clouds(t.m, []platform.Distribution{t.from})))
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
