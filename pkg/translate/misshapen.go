// the misshapen inputs: what in a source is broken or hides something, where a value picked silently could be wrong, gets a decision instead

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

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
		if t.profile != nil {
			if to, ok := t.profile.Map.StorageClasses[cls]; ok {
				t.used["storageClasses/"+cls] = true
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
	// checking if its the target's own and its clusters come with it, if so the claims bind as they are
	if owner == t.to && b.OnCluster {
		return true
	}
	src := t.m.For(owner)
	// invoking tierOf to recognize the class's kind of storage, and targetTier for the target's class of it, theyre defined in translate.go
	tier, st := t.tierOf(b.Class.Provisioner, b.Class.Parameters)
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
	known := fmt.Sprintf("%s is %s's %s class (%s, %s)", cls, src.Name, tier, b.Class.Provisioner, formatParams(b.Class.Parameters))
	// checking if the profile names a class for the tier, if so the claims move to it, the target already has it
	if pc := t.profileClass(tt.Tier); pc != "" {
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
	params := map[string]any{}
	for k, v := range tt.Class.Parameters {
		params[k] = v
	}
	// invoking builtinPerf to carry the source class's IOPS and throughput and compare what each side gives at the claims' sizes, as a class in the export is, its defined below
	why, out := t.builtinPerf(cls, st, tt, b.Class, &src.Translate, params)
	if out {
		for _, c := range cs {
			t.leaveOutClaim(c, fmt.Sprintf("its StorageClass %s gives less on %s than the source's, or SetDrift can't say it doesn't, as decided", cls, t.tgt.Name))
		}
		// checking if ephemeral volumes name it, if so the class is still written, leaving them out would leave out their workloads
		if !slices.ContainsFunc(cs, func(c claim) bool { return c.ephemeral }) {
			return true
		}
	}
	sc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "storage.k8s.io/v1", "kind": "StorageClass",
		"metadata":          map[string]any{"name": cls},
		"provisioner":       prov,
		"parameters":        params,
		"volumeBindingMode": "WaitForFirstConsumer",
		"reclaimPolicy":     "Delete",
	}}
	t.r.Added = append(t.r.Added, sc)
	shown := map[string]string{}
	for k, v := range params {
		shown[k] = fmt.Sprint(v)
	}
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s. %s, so the translation adds a StorageClass %s for %s's class of that kind (%s, %s), and the claims bind. Leave it out if the cluster already has a class by that name",
		claimed, known, cls, t.tgt.Name, prov, formatParams(shown)))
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

// defaultClass takes the export's objects and its claims, and on a target whose clusters come with no default StorageClass, like EKS, gives the claims that name no class one
// without it they stay Pending, the class the source marked default is kept as the default, otherwise the target's default tier is written as one, or a profile's class is named
func (t *translator) defaultClass(objs []*unstructured.Unstructured, claims []claim) {
	if !t.variant.NoDefaultClass {
		return
	}
	var names []string
	for _, c := range claims {
		// checking if the claim names no class and isnt left out, if so it needs the default
		if c.class() == "" && !t.r.Patches[t.patchOf(c.o)].Delete {
			names = append(names, c.what())
		}
	}
	if len(names) == 0 {
		return
	}
	// checking if the export holds a class marked default, if so it stays the default, the class's own patch says so
	for _, o := range exportClasses(objs) {
		if o.GetAnnotations()[defaultClassAnnotation] == "true" {
			return
		}
	}
	claimed := fmt.Sprintf("%s %s no StorageClass, and %s clusters come with no default class", strings.Join(names, ", "), text.Word(len(names), "names", "name"), t.tgt.Name)
	// checking if the profile names the target's general-ssd class, if so it exists on the cluster and only needs marking default
	if t.profile != nil {
		if cls := t.profile.Target.Storage["general-ssd"].Class; cls != "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: mark the profile's class %s the default before applying, kubectl annotate storageclass %s %s=true, or the claims stay Pending", claimed, cls, cls, defaultClassAnnotation))
			return
		}
	}
	// invoking targetTier for the target's default disk tier, its defined in translate.go
	if tier := t.targetTier("general-ssd"); tier != nil {
		// invoking ownProvisioner for the target variant's driver, its defined in variant.go
		prov, _ := t.ownProvisioner(tier.Class.Provisioner)
		params := map[string]any{}
		for k, v := range tier.Class.Parameters {
			params[k] = v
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
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the translation adds the StorageClass %s (%s, %s), marked the default, so they bind; leave it out if the cluster already has a default class", claimed, tier.Tier, prov, formatParams(stringParams(params))))
	}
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
			p.Why = append(p.Why, fmt.Sprintf("%s moves to the target profile's shared-file class %s, as decided, so pods on several nodes can mount it", c.what(), to))
		case AsIs:
			p := &t.r.Patches[t.patchOf(c.o)]
			// checking if it names no class, if so it keeps the default class
			if cls == "" {
				p.Why = append(p.Why, fmt.Sprintf("%s keeps the default class as decided, though its disks attach to one node at a time", c.what()))
			} else {
				p.Why = append(p.Why, fmt.Sprintf("%s keeps StorageClass %s as decided, though its disks attach to one node at a time", c.what(), cls))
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
