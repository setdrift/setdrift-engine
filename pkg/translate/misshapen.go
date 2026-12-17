// the misshapen inputs: what in a source is broken or hides something, where a value picked silently could be wrong, gets a decision instead

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/text"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// claim is one claim of the export, a PersistentVolumeClaim or one of a StatefulSet's claim templates
type claim struct {
	// o is the object holding it, path the JSON pointer of its spec
	o    *unstructured.Unstructured
	path string
	// name is namespace/name, or namespace/statefulset/template for a template
	name string
	spec map[string]any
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
	if c.o.GetKind() == "StatefulSet" {
		return fmt.Sprintf("StatefulSet %s's claim template %s", qualified(c.o), c.name[strings.LastIndex(c.name, "/")+1:])
	}
	return "the claim " + c.name
}

// claimsOf takes the export's objects and gives back their claims, PersistentVolumeClaims and StatefulSets' claim templates, in the objects' order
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
	}
	return out
}

// leaveOutClaim leaves a claim out of the translation, a template's StatefulSet with it, since a StatefulSet can't run without its templates
func (t *translator) leaveOutClaim(c claim, why string) {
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
		var names []string
		for _, c := range cs {
			names = append(names, c.what())
		}
		what := fmt.Sprintf("%s %s StorageClass %s, which isn't in the export, so SetDrift can't tell what kind of storage it is, and on %s a claim whose class doesn't exist stays Pending. Name its %s class in the target profile's map.storageClasses (keep, if %s has a class by that name), or leave the claims out",
			strings.Join(names, ", "), text.Word(len(cs), "names", "name"), cls, t.tgt.Name, t.tgt.Name, t.tgt.Name)
		if t.decide(Decision{Feature: "claim-class/" + cls, What: what, Options: []string{LeaveOut}, Basis: Fingerprint([]any{cls, names})}) == LeaveOut {
			for _, c := range cs {
				t.leaveOutClaim(c, fmt.Sprintf("its StorageClass %s isn't in the export", cls))
			}
		}
	}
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
		if o.GetAnnotations()["storageclass.kubernetes.io/is-default-class"] == "true" {
			return
		}
	}
	claimed := fmt.Sprintf("%s %s no StorageClass, and %s clusters come with no default class", strings.Join(names, ", "), text.Word(len(names), "names", "name"), t.tgt.Name)
	// checking if the profile names the target's general-ssd class, if so it exists on the cluster and only needs marking default
	if t.profile != nil {
		if cls := t.profile.Target.Storage["general-ssd"].Class; cls != "" {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: mark the profile's class %s the default before applying, kubectl annotate storageclass %s storageclass.kubernetes.io/is-default-class=true, or the claims stay Pending", claimed, cls, cls))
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
			"metadata":          map[string]any{"name": tier.Tier, "annotations": map[string]any{"storageclass.kubernetes.io/is-default-class": "true"}},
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
		switch t.decide(Decision{Feature: "shared-claim/" + c.name, What: what, Options: opts, Default: def, Basis: Fingerprint(c.spec)}) {
		case SharedFile:
			p := &t.r.Patches[t.patchOf(c.o)]
			p.Ops = append(p.Ops, Op{Op: "add", Path: c.path + "/storageClassName", Value: to})
			p.Why = append(p.Why, fmt.Sprintf("%s moves to the target profile's shared-file class %s, as decided, so pods on several nodes can mount it", c.what(), to))
		case AsIs:
			p := &t.r.Patches[t.patchOf(c.o)]
			p.Why = append(p.Why, fmt.Sprintf("%s keeps StorageClass %s as decided, though its disks attach to one node at a time", c.what(), cls))
		case LeaveOut:
			t.leaveOutClaim(c, c.what()+" is shared, and "+t.tgt.Name+" would give it a disk")
		}
	}
}

// untracedIdentities takes the export's objects, and has each ServiceAccount a workload runs as that may use the source's cloud with no trace in the export decided
// GKE grants a role to a ServiceAccount itself, with no annotation, and only an export that read the cloud (--cloud) sees it
// under source-floor EKS too: a Pod Identity association names the ServiceAccount in AWS, not in the cluster
func (t *translator) untracedIdentities(objs []*unstructured.Unstructured, cloudRead bool) {
	hidden := map[platform.Distribution]string{platform.GKE: "names no Google service account, and the export didn't read Google Cloud, so a role GKE grants it directly can't be seen"}
	if t.mode == ModeSourceFloor {
		hidden[platform.EKS] = "names no IAM role, and the export didn't read AWS, so an EKS Pod Identity association for it can't be seen"
	}
	why, ok := hidden[t.from]
	// checking if the source hides no grants, the export read the cloud, or the target is the same cloud, if so a grant is seen or still works
	if !ok || cloudRead || t.to == t.from {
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
		// checking if the export doesnt hold it, or the profile's map answers for it, an identity, keep or none, if so theres nothing hidden
		if o == nil || t.used["identities/"+key] {
			continue
		}
		// checking if it names a cloud identity with an annotation, if so its traced
		if slices.ContainsFunc(slices.Collect(maps.Keys(o.GetAnnotations())), func(k string) bool { return len(t.m.ServiceAccountAnnotationOwners(k)) > 0 }) {
			continue
		}
		what := fmt.Sprintf("ServiceAccount %s, which %s %s as, %s: on %s it would have none. Give it its %s identity in the target profile's map.identities, or export again with --cloud to see its roles, or choose none if it uses no %s API",
			key, strings.Join(runs[key], ", "), text.Word(len(runs[key]), "runs", "run"), why, t.tgt.Name, t.tgt.Name, clouds(t.m, []platform.Distribution{t.from}))
		if t.decide(Decision{Feature: "identity-trace/" + key, What: what, Options: []string{NoIdentity}, Basis: Fingerprint(o.Object)}) == NoIdentity {
			p := &t.r.Patches[t.patchOf(o)]
			p.Why = append(p.Why, fmt.Sprintf("uses no %s identity, as decided", clouds(t.m, []platform.Distribution{t.from})))
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
