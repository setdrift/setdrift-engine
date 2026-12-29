// writes a target profile from an export, for setdrift target-profile: what the cluster is, so a translation back to it gives it as it was
// its objects part holds what a trip to another platform loses, the platform's own drivers, parameters, annotations and zone pins, read from the export, never remembered by a translation

package translate

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// defaultClassAnnotation marks a cluster's default StorageClass, which a translation to another platform takes off
const defaultClassAnnotation = "storageclass.kubernetes.io/is-default-class"

// ProfileFor takes an export's objects, the platform the profile is for, its name and region, and gives back a target profile of the cluster
// for the export's own platform its objects part holds what each object loses on a trip to another platform
// for another platform it holds the classes an earlier version of SetDrift recorded for that platform, read once from the export's setdrift.io/source-class records
func ProfileFor(objs []*unstructured.Unstructured, from, d platform.Distribution, name, region string, m *capability.Map) (*targetprofile.Profile, error) {
	pl := m.For(d)
	if pl == nil {
		return nil, fmt.Errorf("no capability map for %s: target-profile knows %s", d, m.Names("and"))
	}
	p := &targetprofile.Profile{APIVersion: targetprofile.APIVersion, Kind: targetprofile.Kind, Metadata: targetprofile.Metadata{Name: name}, Target: targetprofile.Target{Platform: string(d), Region: region}, Objects: map[string]targetprofile.Object{}}
	g := generator{m: m, d: d}
	for _, o := range objs {
		var set map[string]any
		// checking if the profile is for the export's own platform, if so the object is read as it is, otherwise only the records of that platform are
		if from == d {
			set = g.own(o)
		} else {
			set = g.recorded(o)
		}
		if len(set) > 0 {
			p.Objects[objectKey(o)] = targetprofile.Object{Set: set}
		}
	}
	// invoking exportVariant for the variant the export's classes show, builtinStorage for the built-in classes its claims name, and exportLoadBalancerClass for the class its load balancers have, theyre defined below
	if from == d {
		p.Target.Variant = exportVariant(objs, pl)
		p.Target.Storage = builtinStorage(objs, d, m)
		p.Target.LoadBalancerClass = exportLoadBalancerClass(objs)
	}
	return p, nil
}

// builtinStorage takes the export's objects, its platform and the capability map, and gives back a tier for each built-in class of the platform its claims name that the export doesn't hold, the cluster has it
// so a translation back leaves out the class a trip away wrote for those claims, and they bind to the cluster's own, a tier two such classes share is left out, nil when theres none
func builtinStorage(objs []*unstructured.Unstructured, d platform.Distribution, m *capability.Map) map[string]targetprofile.StorageTier {
	have := exportClasses(objs)
	byTier := map[string][]string{}
	for _, c := range claimsOf(objs) {
		cls := c.class()
		// checking if the claim names a class the export doesnt hold, if not theres nothing the cluster has beside it
		if cls == "" || have[cls] != nil {
			continue
		}
		// invoking BuiltinClass and TierOf for the platform's built-in by that name and its kind of storage, theyre defined in pkg/capability
		owner, b := m.BuiltinClass(cls, d)
		if b == nil || owner != d {
			continue
		}
		if tier, _ := m.TierOf(b.Class.Provisioner, b.Class.Parameters); tier != "" && !slices.Contains(byTier[tier], cls) {
			byTier[tier] = append(byTier[tier], cls)
		}
	}
	out := map[string]targetprofile.StorageTier{}
	for tier, names := range byTier {
		if len(names) == 1 {
			out[tier] = targetprofile.StorageTier{Class: names[0]}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// exportLoadBalancerClass takes the export's objects and gives back the load balancer class its LoadBalancer Services all have, NoLoadBalancerClass when none has one, empty when they differ or there are none
// a translation back writes it, so a Service the cluster's controller took by annotation, with no class, doesn't get a class only another kind of cluster serves
func exportLoadBalancerClass(objs []*unstructured.Unstructured) string {
	seen := map[string]bool{}
	for _, o := range objs {
		if o.GetKind() != "Service" || o.GetAPIVersion() != "v1" {
			continue
		}
		typ, _, _ := unstructured.NestedString(o.Object, "spec", "type")
		cls, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass")
		if typ == "LoadBalancer" || cls != "" {
			seen[cmp.Or(cls, targetprofile.NoLoadBalancerClass)] = true
		}
	}
	if len(seen) != 1 {
		return ""
	}
	for cls := range seen {
		return cls
	}
	return ""
}

// generator holds what writing one profile needs, the capability map and the platform the profile is for
type generator struct {
	m *capability.Map
	d platform.Distribution
}

// owns tells if the platform the profile is for is among a value's owners
func (g generator) owns(owners []platform.Distribution) bool {
	return slices.Contains(owners, g.d)
}

// objectKey gives back an object's key in a profile's objects part, Kind/namespace/name, or Kind/name for a cluster-scoped one
func objectKey(o *unstructured.Unstructured) string {
	if o.GetNamespace() == "" {
		return o.GetKind() + "/" + o.GetName()
	}
	return o.GetKind() + "/" + o.GetNamespace() + "/" + o.GetName()
}

// own takes an object of the export's own platform, and gives back the fields a trip to another platform changes, set to the values it has, by dotted path
func (g generator) own(o *unstructured.Unstructured) map[string]any {
	set := map[string]any{}
	switch o.GroupVersionKind().GroupKind().String() {
	case "StorageClass.storage.k8s.io":
		g.class(o, set, "provisioner", "parameters")
		// the default mark, only "true" as Kubernetes reads it, is taken off on the way to another platform, which keeps its own default
		if v := o.GetAnnotations()[defaultClassAnnotation]; v == "true" && len(set) > 0 {
			set["metadata.annotations."+defaultClassAnnotation] = v
		}
	case "VolumeSnapshotClass.snapshot.storage.k8s.io":
		g.class(o, set, "driver", "parameters")
	case "SecretProviderClass.secrets-store.csi.x-k8s.io":
		g.class(o, set, "spec.provider", "spec.parameters")
	case "Service":
		g.annotations(o, set, g.m.ServiceAnnotationOwners)
		if cls, _, _ := unstructured.NestedString(o.Object, "spec", "loadBalancerClass"); cls != "" && g.owns(g.m.LoadBalancerClassOwners(cls)) {
			set["spec.loadBalancerClass"] = cls
		}
	case "Ingress.networking.k8s.io":
		g.annotations(o, set, g.m.IngressAnnotationOwners)
		if cls, _, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName"); cls != "" && g.owns(g.m.IngressClassOwners(cls)) {
			set["spec.ingressClassName"] = cls
		}
	}
	g.zonePins(o, set)
	return set
}

// class takes a class, the dotted paths of the field that names its driver and of its parameters, and sets both when the driver is the platform's own
func (g generator) class(o *unstructured.Unstructured, set map[string]any, field, params string) {
	drv, _, _ := unstructured.NestedString(o.Object, strings.Split(field, ".")...)
	owners := g.m.ProvisionerOwners(drv)
	owners = append(owners, g.m.SecretProviderClassOwners(drv)...)
	owners = append(owners, g.m.SecretStoreProviderOwners(drv)...)
	// checking if the driver is the platform's own, if not a translation doesnt change it
	if !g.owns(owners) {
		return
	}
	set[field] = drv
	if pm, ok, _ := unstructured.NestedMap(o.Object, strings.Split(params, ".")...); ok {
		set[params] = pm
	}
}

// annotations takes an object and the owners of its kind's annotations, and sets each annotation that is the platform's own
func (g generator) annotations(o *unstructured.Unstructured, set map[string]any, owners func(string) []platform.Distribution) {
	for _, k := range slices.Sorted(maps.Keys(o.GetAnnotations())) {
		if g.owns(owners(k)) {
			set["metadata.annotations."+k] = o.GetAnnotations()[k]
		}
	}
}

// zonePins takes a Pod or workload and sets each node label it selects on that is the platform's own or names a zone or region, which a trip to another platform relaxes
func (g generator) zonePins(o *unstructured.Unstructured, set map[string]any) {
	base, ok := podSpecPath(o.GetKind())
	if !ok {
		return
	}
	sel, _, _ := unstructured.NestedStringMap(o.Object, append(append([]string{}, base...), "nodeSelector")...)
	for _, k := range slices.Sorted(maps.Keys(sel)) {
		_, sourceValued := sourceValuedLabels[k]
		if sourceValued || g.owns(g.m.NodeLabelOwners(k)) {
			set[strings.Join(base, ".")+".nodeSelector."+k] = sel[k]
		}
	}
}

// recorded takes a class of the export, and gives back the driver and parameters an earlier version of SetDrift recorded for the platform the profile is for, nothing when it recorded none
func (g generator) recorded(o *unstructured.Unstructured) map[string]any {
	field, params := "", ""
	switch o.GroupVersionKind().GroupKind().String() {
	case "StorageClass.storage.k8s.io":
		field, params = "provisioner", "parameters"
	case "VolumeSnapshotClass.snapshot.storage.k8s.io":
		field, params = "driver", "parameters"
	case "SecretProviderClass.secrets-store.csi.x-k8s.io":
		field, params = "spec.provider", "spec.parameters"
	default:
		return nil
	}
	// invoking sourceOf to read the record by the field's own name, its defined in source.go
	rec, ok := sourceOf(annotationsOf(o), field[strings.LastIndex(field, ".")+1:])
	// checking if theres a record for this platform, if not the class isnt in the profile
	if !ok || platform.Distribution(rec.Platform) != g.d {
		return nil
	}
	set := map[string]any{field: rec.Value}
	if len(rec.Parameters) > 0 {
		set[params] = anyMap(rec.Parameters)
	}
	return set
}

// exportVariant takes the export's objects and its platform, and gives back the variant its StorageClasses show, empty for the platform's first
// a variant is told by a provisioner only it writes, like EKS standard's ebs.csi.aws.com
func exportVariant(objs []*unstructured.Unstructured, pl *capability.Platform) string {
	for _, v := range pl.Variants {
		for _, prov := range v.Provisioners {
			for _, o := range objs {
				if got, _, _ := unstructured.NestedString(o.Object, "provisioner"); o.GetKind() == "StorageClass" && got == prov {
					return v.Name
				}
			}
		}
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
