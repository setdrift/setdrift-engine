// applies the target's variant and its region and account to a translation, like EKS standard against Auto Mode, or a move to another region
// within one cloud, allowed only with a target profile, only what the profile says differs is rewritten

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/portability"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// variantOf takes the target's entry and the profile, and gives back the variant the profile names, the platform's default without one
func variantOf(tgt *capability.Platform, prof *targetprofile.Profile) *capability.Variant {
	name := ""
	// checking if the profile names a variant
	if prof != nil {
		name = prof.Target.Variant
	}
	return tgt.Variant(name)
}

// withVariant takes the target's entry and its variant, and gives back the entry with what the variant writes differently, its provisioners, load balancer class and node pools
// the map's own entry is never changed, a copy is
func withVariant(tgt *capability.Platform, v *capability.Variant) *capability.Platform {
	// checking if the variant writes anything differently, the default writes the platform's own
	if v == nil || (len(v.Provisioners) == 0 && v.LoadBalancerClass == "" && !v.NoNodePools) {
		return tgt
	}
	cp := *tgt
	tr := &cp.Translate
	tr.Storage = slices.Clone(tr.Storage)
	// going through each tier, its class takes the variant's provisioner
	for i := range tr.Storage {
		if to, ok := v.Provisioners[tr.Storage[i].Class.Provisioner]; ok {
			tr.Storage[i].Class.Provisioner = to
		}
	}
	if to, ok := v.Provisioners[tr.SnapshotDriver]; ok {
		tr.SnapshotDriver = to
	}
	if v.LoadBalancerClass != "" {
		tr.LoadBalancer.Class = v.LoadBalancerClass
	}
	// checking if the variant has no node pools to select, if so a pool label has nothing to become
	if v.NoNodePools {
		tr.Nodes.Pools = nil
	}
	return &cp
}

// withZones takes the target's entry and the profile, and gives back the entry with each tier whose disks attach only to VMs in a zone written as its nonZonal class, when the profile names no zones, and those tiers
// without zones the target's nodes may not be in any, and such a disk wouldn't attach, so the class that attaches to any VM is the safe default, the profile's zones override it
// the map's own entry is never changed, a copy is
func withZones(tgt *capability.Platform, prof *targetprofile.Profile) (*capability.Platform, map[string]string) {
	if prof != nil && len(prof.Target.Zones) > 0 {
		return tgt, nil
	}
	swapped := map[string]string{}
	cp := *tgt
	tr := &cp.Translate
	tr.Storage = slices.Clone(tr.Storage)
	for i := range tr.Storage {
		st := &tr.Storage[i]
		if st.NonZonal == nil {
			continue
		}
		swapped[st.Tier] = fmt.Sprint(st.Class.Parameters[st.Parameter])
		st.Class, st.Performance, st.NonZonal = *st.NonZonal, nil, nil
		// what the zonal disk needs of the nodes and how it bills aren't the class written's
		st.Needs, st.Cost, st.Attach = "", "", ""
	}
	if len(swapped) == 0 {
		return tgt, nil
	}
	return &cp, swapped
}

// ownProvisioner takes a provisioner the target platform owns and gives back the one its variant writes for it, like Auto Mode's EBS driver for the standard one, and whether it differs
// any variant's provisioner reads as the platform's default first, then as the target variant's
func (t *translator) ownProvisioner(prov string) (string, bool) {
	base := prov
	// going through the platform's variants for one that writes this provisioner in place of the default's
	for _, v := range t.m.For(t.to).Variants {
		for from, to := range v.Provisioners {
			if to == prov {
				base = from
			}
		}
	}
	want := base
	// checking if the target variant writes another for it
	if to, ok := t.variant.Provisioners[base]; ok {
		want = to
	}
	return want, want != prov
}

// sameStorageClass takes a StorageClass of the target platform's own, in a translation within one cloud, and rewrites only what the profile says differs
// the profile's class for its tier takes its claims, as across clouds, otherwise its provisioner becomes the target variant's and its parameters stay, the same driver family reads them
func (t *translator) sameStorageClass(p *Patch, ref string, c map[string]any) {
	prov, _ := c["provisioner"].(string)
	params := map[string]string{}
	if pm, ok := c["parameters"].(map[string]any); ok {
		for k, v := range pm {
			params[k] = fmt.Sprint(v)
		}
	}
	tier, src := t.tierOf(prov, params)
	// checking if the profile names a class for its tier, if so its left out and its claims move, as across clouds
	if tt := t.targetTier(tier); tt != nil {
		iops, thr, _ := perfOf(src, params)
		if t.useProfileClass(p, ref, tt, src, params, iops, thr) {
			return
		}
	}
	// invoking ownProvisioner for the target variant's driver, its defined above
	if want, differs := t.ownProvisioner(prov); differs {
		p.Ops = append(p.Ops, Op{Op: "replace", Path: "/provisioner", Value: want})
		p.Why = append(p.Why, fmt.Sprintf("provisioner %s becomes %s, the %s %s driver; its parameters stay, the same driver family reads them", prov, want, t.variant.Name, t.tgt.Name))
	}
}

// sameSnapshotClass takes a VolumeSnapshotClass of the target platform's own driver, in a translation within one cloud, and points it at the target variant's driver
func (t *translator) sameSnapshotClass(p *Patch, drv string) {
	if want, differs := t.ownProvisioner(drv); differs {
		p.Ops = append(p.Ops, Op{Op: "replace", Path: "/driver", Value: want})
		p.Why = append(p.Why, fmt.Sprintf("driver %s becomes %s, the %s %s driver", drv, want, t.variant.Name, t.tgt.Name))
	}
}

// sameLoadBalancerClass takes a Service's patch and its load balancer class, in a translation within one cloud, and moves a class of the platform's to the target variant's
// a class of a controller of the user's own, like a MetalLB one, stays
// the target profile's loadBalancerClass, when it names one, is the class instead, none taking the platform's class off
func (t *translator) sameLoadBalancerClass(p *Patch, cls string) {
	want := t.tgt.Translate.LoadBalancer.Class
	own := []string{t.m.For(t.to).Translate.LoadBalancer.Class}
	for _, v := range t.m.For(t.to).Variants {
		own = append(own, v.LoadBalancerClass)
	}
	// invoking profileLBClass for the profile's class, its defined in translate.go
	if pc, ok := t.profileLBClass(); ok {
		switch {
		// checking if its a class of the user's own controller, or already the profile's, if so it stays
		case cls == pc || (cls != "" && !slices.Contains(own, cls)):
		case pc == "":
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/loadBalancerClass"})
			p.Why = append(p.Why, fmt.Sprintf("load balancer class %s removed: the target profile's loadBalancerClass is none", cls))
		case cls == "":
			p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/loadBalancerClass", Value: pc})
			p.Why = append(p.Why, fmt.Sprintf("load balancer class %s added: the target profile's loadBalancerClass", pc))
		default:
			p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/loadBalancerClass", Value: pc})
			p.Why = append(p.Why, fmt.Sprintf("load balancer class %s becomes %s, the target profile's loadBalancerClass", cls, pc))
		}
		return
	}
	// checking if its one of the platform's classes and not the target variant's
	if cls == "" || want == "" || cls == want || !slices.Contains(own, cls) {
		return
	}
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/loadBalancerClass", Value: want})
	p.Why = append(p.Why, fmt.Sprintf("load balancer class %s becomes %s, the %s %s's", cls, want, t.variant.Name, t.tgt.Name))
}

// poolless tells if a label is the target platform's own node pool label and the target variant has no node pools, like GKE Autopilot
func (t *translator) poolless(k string) bool {
	return t.variant.NoNodePools && slices.Contains(t.m.For(t.to).Translate.Nodes.Pools, k)
}

// regionNotes takes the export's objects and, when the profile moves the cluster to another region or account on the same cloud, notes each value bound to the source's
// the region-portability findings are the list, each one names the object, the field and what it's bound to, for the user to map in the profile or change by hand
func (t *translator) regionNotes(objs []*unstructured.Unstructured) {
	prof := t.profile
	// checking if the profile names a region or an account, and the source is on the target's cloud, across clouds every such value is another cloud's anyway
	if prof == nil || (prof.Target.Region == "" && prof.Target.Account == "") || t.m.For(t.from) == nil || t.m.For(t.from).Cloud != t.tgt.Cloud {
		return
	}
	found := map[string][]string{}
	for _, o := range objs {
		ref := strings.TrimPrefix(o.GetKind()+" "+qualified(o), " ")
		// invoking portability.Scan for the values bound to a region or account, its defined in pkg/portability/portability.go
		for _, f := range portability.Scan(ref, o.Object) {
			// checking if its bound to somewhere other than the profile's region and account, if not it works on the target as it is
			if !t.elsewhere(f.Match.Bound) || strings.Contains(f.Path, "annotations."+capability.SourceClassAnnotation) {
				continue
			}
			found[ref] = append(found[ref], fmt.Sprintf("%s (%s, bound to %s)", f.Path, f.Match.Kind, f.Match.Bound))
		}
	}
	for _, ref := range slices.Sorted(maps.Keys(found)) {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s holds values bound to the source's region or account, which break in %s: %s. Map them in the target profile, or change them by hand", ref, t.where(), strings.Join(slices.Compact(found[ref]), "; ")))
	}
}

// elsewhere takes what a value is bound to, like "us-east-2, account 111122223333", and tells if its another region or account than the profile's
// one with no region or account the profile names, like a subnet's VPC, is always elsewhere, a new region has new subnets
func (t *translator) elsewhere(bound string) bool {
	tg := t.profile.Target
	if tg.Region != "" && strings.Contains(bound, tg.Region) && (tg.Account == "" || strings.Contains(bound, tg.Account)) {
		return false
	}
	if tg.Region == "" && tg.Account != "" && strings.Contains(bound, tg.Account) {
		return false
	}
	return true
}

// where words the profile's region and account for a note, like us-west-2, account 123456789012
func (t *translator) where() string {
	tg := t.profile.Target
	var ws []string
	if tg.Region != "" {
		ws = append(ws, tg.Region)
	}
	if tg.Account != "" {
		ws = append(ws, "account "+tg.Account)
	}
	return strings.Join(ws, ", ")
}

// variantTitle gives back how people read a variant, its title, its name without one
func variantTitle(v *capability.Variant) string {
	if v.Title != "" {
		return v.Title
	}
	return v.Name
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
