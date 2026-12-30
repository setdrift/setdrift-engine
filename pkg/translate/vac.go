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
	// the tiers as a VolumeAttributesClass's parameters name the IOPS and throughput, ForAttributes is defined in pkg/capability/capability.go
	var asSrc, asTgt *capability.StorageTier
	if src != nil && tt != nil && tt.Performance != nil && src.Performance != nil {
		s, d := *src, *tt
		s.Performance, d.Performance = src.Performance.ForAttributes(), tt.Performance.ForAttributes()
		asSrc, asTgt = &s, &d
		iops, thr, _ := perfOf(asSrc, params)
		why = t.carry(ref, asSrc, asTgt, params, newParams, iops, thr)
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
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/driverName", Value: tt.Class.Provisioner}, Op{Op: "replace", Path: "/parameters", Value: newParams})
	p.Why = append(p.Why, fmt.Sprintf("driver %s becomes %s, %s's %s driver, so the claims naming it provision", drv, tt.Class.Provisioner, t.tgt.Name, tt.Tier))
	p.Why = append(p.Why, why...)
}

// vacClaims takes the claims naming a VolumeAttributesClass left out, and takes the name off each, a claim and a StatefulSet's claim templates, so the claim provisions with its StorageClass
func (t *translator) vacClaims(objs []*unstructured.Unstructured) {
	if len(t.vacOut) == 0 {
		return
	}
	for _, o := range objs {
		switch o.GetKind() {
		case "PersistentVolumeClaim":
			if n, _, _ := unstructured.NestedString(o.Object, "spec", "volumeAttributesClassName"); slices.Contains(t.vacOut, n) {
				p := &t.r.Patches[t.patchOf(o)]
				p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/volumeAttributesClassName"})
				p.Why = append(p.Why, fmt.Sprintf("volumeAttributesClassName %s removed: the VolumeAttributesClass is left out", n))
			}
		case "StatefulSet":
			tmpls, _, _ := unstructured.NestedSlice(o.Object, "spec", "volumeClaimTemplates")
			for i, tm := range tmpls {
				m, _ := tm.(map[string]any)
				if n, _, _ := unstructured.NestedString(m, "spec", "volumeAttributesClassName"); slices.Contains(t.vacOut, n) {
					p := &t.r.Patches[t.patchOf(o)]
					p.Ops = append(p.Ops, Op{Op: "remove", Path: fmt.Sprintf("/spec/volumeClaimTemplates/%d/spec/volumeAttributesClassName", i)})
					p.Why = append(p.Why, fmt.Sprintf("volumeAttributesClassName %s removed from claim template %d: the VolumeAttributesClass is left out", n, i))
				}
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
