// translates a VolumeAttributesClass of another platform's driver, the IOPS and throughput a claim naming it gets, which win over its StorageClass's
// the external provisioner refuses a claim whose class names another driver, kubernetes-csi/external-provisioner@v6.4.1 pkg/controller/controller.go:813-823, so left as it is the claim stays Pending
// a driver takes its parameters over the StorageClass's, kubernetes-sigs/aws-ebs-csi-driver@v1.70.0 pkg/driver/controller.go:259-292, kubernetes-sigs/azuredisk-csi-driver@v1.36.4 pkg/azuredisk/controllerserver.go:78-122

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
)

// volumeAttributesClass takes a VolumeAttributesClass's patch, its ref and the object, and writes it for the target's driver with the source's IOPS and throughput as the target's tier reads them
// when the target's tier takes neither, or the class carries nothing over, its left out and the claims naming it lose the name, so they bind with their StorageClass's performance, said in a note
func (t *translator) volumeAttributesClass(p *Patch, ref string, o *unstructured.Unstructured) {
	drv, _, _ := unstructured.NestedString(o.Object, "driverName")
	if !t.foreign(t.m.ProvisionerOwners(drv)) {
		return
	}
	params, _, _ := unstructured.NestedStringMap(o.Object, "parameters")
	tier, src := t.tierOf(drv, params)
	tt := t.targetTier(tier)
	newParams := map[string]any{}
	var why []string
	// decided is true when the user left it out already, for storage-attributes
	decided := false
	// the tiers as a VolumeAttributesClass's parameters name the IOPS and throughput, ForAttributes is defined in pkg/capability/capability.go
	var asSrc, asTgt *capability.StorageTier
	if src != nil && tt != nil && tt.Performance != nil && src.Performance != nil {
		s, d := *src, *tt
		s.Performance, d.Performance = src.Performance.ForAttributes(), tt.Performance.ForAttributes()
		asSrc, asTgt = &s, &d
		iops, thr, _ := perfOf(asSrc, params)
		// invoking unreadPerf to say a value its driver can't read, or reads as bytes, so none is dropped without a word, its defined in translate.go
		t.unreadPerf(ref, asSrc, asTgt, params)
		// the claims naming it, of every StorageClass, whose smallest its values must fit
		var claims []claimAt
		for _, cs := range t.claimGi {
			for _, ca := range cs {
				if ca.vac == o.GetName() {
					claims = append(claims, ca)
				}
			}
		}
		var cut []string
		why, cut = t.carry(ref, asSrc, asTgt, params, newParams, iops, thr, claims, true, false)
		// checking if its values don't fit the claims naming it, if so it's the below-source decision with no default, below-source writes what they take
		if len(cut) > 0 {
			what := fmt.Sprintf("%s is written for %s's %s class, which takes less than it sets, %s. below-source writes that, and you set the rest by hand, or a larger claim", ref, t.tgt.Name, tt.Tier, strings.Join(cut, "; "))
			if t.decide(Decision{Feature: "storage-floor/" + "VolumeAttributesClass/" + o.GetName(), What: what, Options: []string{BelowSource}, Basis: Fingerprint(o.Object)}) == "" {
				return
			}
			why = append(why, "written below the source's performance, as decided")
		}
	}
	// checking if the target's class may come out as a disk type that takes none of them, if so its claims there would stay Pending, and it's a decision with no default
	// as-is writes the class with them, leave-out takes it out as below, its claims getting their StorageClass's performance
	if len(newParams) > 0 && tt.MayComeOutAs != "" {
		what := fmt.Sprintf("%s sets %s on %s's %s class, which comes out as %s on a node whose machine can't attach the other type, and %s's driver refuses a VolumeAttributesClass setting IOPS or throughput on %s, so a claim naming it there stays Pending. as-is writes it, for nodes whose disks take them; leave-out leaves it out, and the claims naming it get their StorageClass's performance",
			ref, formatParams(params), t.tgt.Name, tt.Tier, tt.MayComeOutAs, t.tgt.Name, tt.MayComeOutAs)
		if t.decide(Decision{Feature: "storage-attributes/" + o.GetName(), What: what, Options: []string{AsIs, LeaveOut}, Basis: Fingerprint(o.Object)}) == LeaveOut {
			newParams, decided = map[string]any{}, true
		}
	}
	// checking if it's left out and it sets anything, if so its claims get their StorageClass's performance on the target, which SetDrift can't say holds what it set, and it's the below-source decision with no default
	// below-source leaves it out, the claims naming it getting their StorageClass's, unless leave-out was decided already for storage-attributes
	if len(newParams) == 0 && len(params) > 0 && !decided {
		what := fmt.Sprintf("%s sets %s, which %s's class for it doesn't take, so it's left out and the claims naming it get their StorageClass's performance on %s, which may be less. below-source leaves it out, for you to set what the claims need by hand",
			ref, formatParams(params), t.tgt.Name, t.tgt.Name)
		if t.decide(Decision{Feature: "storage-floor/" + "VolumeAttributesClass/" + o.GetName(), What: what, Options: []string{BelowSource}, Basis: Fingerprint(o.Object)}) == "" {
			return
		}
	}
	if len(newParams) == 0 {
		t.vacOut = append(t.vacOut, o.GetName())
		p.Delete = true
		p.Why = append(p.Why, fmt.Sprintf("left out: its parameters (%s) are %s's, and %s's class for them takes none of its IOPS or throughput, so the claims naming it lose the name and get their StorageClass's", formatParams(params), drv, t.tgt.Name))
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s (%s) is left out, and the claims naming it get their StorageClass's performance on %s: set what they need on the target by hand", ref, formatParams(params), t.tgt.Name))
		return
	}
	// the parameters the target's driver doesn't take, like a volume type, which the claim's StorageClass sets on the target
	var dropped []string
	for _, k := range slices.Sorted(maps.Keys(params)) {
		if !strings.EqualFold(k, asSrc.Performance.IOPS) && !strings.EqualFold(k, asSrc.Performance.Throughput) {
			dropped = append(dropped, k+"="+params[k])
		}
	}
	if len(dropped) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s's settings %s don't carry over to %s: the claims' StorageClass sets the disk type there", ref, strings.Join(dropped, ", "), t.tgt.Name))
	}
	// recording what it sets on the target, for the claims naming it, which vacSetsBoth in translate.go reads
	if t.vacSets == nil {
		t.vacSets = map[string]vacSet{}
	}
	t.vacSets[o.GetName()] = vacSet{iops: newParams[asTgt.Performance.IOPS] != nil, thr: asTgt.Performance.Throughput != "" && newParams[asTgt.Performance.Throughput] != nil}
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/driverName", Value: tt.Class.Provisioner}, Op{Op: "replace", Path: "/parameters", Value: newParams})
	p.Why = append(p.Why, fmt.Sprintf("driver %s becomes %s, %s's %s driver, so the claims naming it provision", drv, tt.Class.Provisioner, t.tgt.Name, tt.Tier))
	p.Why = append(p.Why, why...)
}

// vacClaims takes the objects naming a VolumeAttributesClass left out, and takes the name off each, so the claim provisions with its StorageClass
// every object is walked for volumeAttributesClassName at any depth, a claim, a StatefulSet's claim templates, a Pod template's ephemeral volume claim template, a bound PersistentVolume,
// and an operator's own kind that embeds a claim spec, so a kind SetDrift doesn't know never keeps a name the target has no class for, its status and metadata aside
func (t *translator) vacClaims(objs []*unstructured.Unstructured) {
	if len(t.vacOut) == 0 {
		return
	}
	for _, o := range objs {
		var paths []string
		var names []string
		for _, k := range slices.Sorted(maps.Keys(o.Object)) {
			if k == "status" || k == "metadata" {
				continue
			}
			vacRefs(o.Object[k], "/"+escape(k), t.vacOut, &paths, &names)
		}
		if len(paths) == 0 {
			continue
		}
		p := &t.r.Patches[t.patchOf(o)]
		for i, at := range paths {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: at})
			p.Why = append(p.Why, fmt.Sprintf("volumeAttributesClassName %s removed at %s: the VolumeAttributesClass is left out", names[i], at))
		}
	}
}

// vacRefs walks a value at the JSON pointer at, and adds the pointer of each volumeAttributesClassName naming one of out to paths, and the name to names
func vacRefs(v any, at string, out []string, paths, names *[]string) {
	switch v := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(v)) {
			if n, ok := v[k].(string); ok && k == "volumeAttributesClassName" && slices.Contains(out, n) {
				*paths = append(*paths, at+"/"+escape(k))
				*names = append(*names, n)
				continue
			}
			vacRefs(v[k], at+"/"+escape(k), out, paths, names)
		}
	case []any:
		for i, it := range v {
			vacRefs(it, fmt.Sprintf("%s/%d", at, i), out, paths, names)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
