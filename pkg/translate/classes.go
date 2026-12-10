// translates the classes and Ingresses that name another platform's controller or driver, Ingress, IngressClass, VolumeSnapshotClass and SecretProviderClass

package translate

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
	"sigs.k8s.io/yaml"
)

// ingress takes an Ingress's patch, its ref for messages and the object, and carries it over to the target's controller, keeping its exposure, internal stays internal, written explicitly
// another platform's class and annotations go, those that configured its load balancer (certificates, health checks, WAF) are listed for the README
func (t *translator) ingress(p *Patch, ref string, o *unstructured.Unstructured) {
	ann := o.GetAnnotations()
	clsName, _, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName")
	clsAnn := ann["kubernetes.io/ingress.class"]
	cls := clsName
	// checking if theres no ingressClassName, if so the older class annotation names the class
	if cls == "" {
		cls = clsAnn
	}
	// checking if the class belongs to another platform's controller, a self-managed one like nginx or traefik comes over as it is
	if cls == "" || !t.foreign(t.m.IngressClassOwners(cls)) {
		return
	}
	// invoking ingressExposure to read whether the source Ingress is internal or external, its defined below
	exp, source := t.ingressExposure(cls, ann)
	tgt := t.tgt.Translate.Ingress
	// checking if its internal and the target's controller only offers public Ingresses, if so the user decides
	if exp == "internal" && tgt.InternalUnsupported {
		what := fmt.Sprintf("%s is an internal Ingress (%s), and %s's Ingress controller (%s) offers only public ones. equivalent makes it public on %s, so restrict who can reach it yourself; leave-out leaves it for you to put behind an internal load balancer of your own", ref, source, t.tgt.Name, tgt.ClassName, t.tgt.Name)
		// invoking decide for the user's choice, leave-out takes it out, equivalent makes it public, its defined in translate.go
		switch t.decide(Decision{Feature: "ingress/" + qualified(o), What: what, Options: []string{Equivalent, LeaveOut}, Basis: Fingerprint(o.Object)}) {
		case LeaveOut:
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
			return
		case Equivalent:
			exp = "external"
		// with no choice yet the Ingress stays as it is until the user decides
		default:
			return
		}
	}
	var dropped []string
	// going through its annotations, sorted
	for _, k := range slices.Sorted(maps.Keys(ann)) {
		// checking if its the class annotation or another platform's, if so its removed
		if k == "kubernetes.io/ingress.class" || t.foreign(t.m.IngressAnnotationOwners(k)) {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
			// checking if its a setting rather than the class or exposure, if so its listed as dropped
			if k != "kubernetes.io/ingress.class" && !t.exposureKey(k) {
				dropped = append(dropped, k)
			}
		}
	}
	// checking if the class is named in the spec, if so its removed there too
	if clsName != "" {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/ingressClassName"})
	}
	want := map[string]string{}
	// checking if the target names its class by annotation, if so the class annotation is written for the exposure
	if tgt.ClassAnnotation {
		want["kubernetes.io/ingress.class"] = tgt.ExternalClass
		// checking if its internal, if so the internal class is used
		if exp == "internal" {
			want["kubernetes.io/ingress.class"] = tgt.InternalClass
		}
		// otherwise the target class goes in the spec, with the exposure annotations
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/ingressClassName", Value: tgt.ClassName})
		// checking if the target profile requires its ingress class, if so an object exception can't change it
		if t.profile != nil && t.profile.Target.Ingress != nil && t.profile.Target.Ingress.Required {
			t.require(p, "/spec/ingressClassName", "target.ingress requires "+tgt.ClassName)
		}
		want = tgt.External
		// checking if its internal, if so the internal annotations are used
		if exp == "internal" {
			want = tgt.Internal
		}
	}
	// checking if annotations are to be added and the Ingress has none, if so the map is added first
	if len(want) > 0 && len(ann) == 0 {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{}})
	}
	// adding each annotation, sorted
	for _, k := range slices.Sorted(maps.Keys(want)) {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(k), Value: want[k]})
	}
	p.Why = append(p.Why, fmt.Sprintf("%s Ingress (%s) moves from class %s to %s's controller, written explicitly", exp, source, cls, t.tgt.Name))
	// checking if any settings were dropped, if so its said in a note
	if len(dropped) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: its load balancer settings (%s) were dropped, set %s's equivalents for them (certificates, health checks, WAF) by hand", ref, strings.Join(dropped, ", "), t.tgt.Name))
	}
}

// exposureKey takes an annotation key and tells if its a platform's Ingress exposure annotation, which is rewritten rather than dropped
func (t *translator) exposureKey(k string) bool {
	// checking each platform's exposure annotation
	for _, pl := range t.m.Platforms {
		// checking if this platform's exposure annotation is the key
		if pl.Translate.Ingress.ExposureAnnotation == k {
			return true
		}
	}
	return false
}

// ingressExposure takes an Ingress's class and annotations and reads its exposure on the platform its class belongs to, and says what it went by
func (t *translator) ingressExposure(cls string, ann map[string]string) (exposure, source string) {
	// going through every platform, by its exposure annotation and then its classes
	for _, pl := range t.m.Platforms {
		ing := pl.Translate.Ingress
		// checking if the Ingress has this platform's exposure annotation
		if v, ok := ann[ing.ExposureAnnotation]; ok && ing.ExposureAnnotation != "" {
			// checking if its value means internal or external
			switch {
			case slices.Contains(ing.InternalValues, v):
				return "internal", ing.ExposureAnnotation + ": " + v
			case slices.Contains(ing.ExternalValues, v):
				return "external", ing.ExposureAnnotation + ": " + v
			}
		}
		// checking if the class is this platform's internal class
		if ing.InternalClass != "" && cls == ing.InternalClass {
			return "internal", "class " + cls
		}
		// checking if the class is this platform's external class
		if ing.ExternalClass != "" && cls == ing.ExternalClass {
			return "external", "class " + cls
		}
	}
	// then going by the default of the platforms that own the class
	for _, d := range t.m.IngressClassOwners(cls) {
		// checking if this platform has a default exposure
		if p := t.m.For(d); p != nil && p.Translate.Ingress.Default != "" {
			return p.Translate.Ingress.Default, "the default of " + p.Name + "'s class " + cls
		}
	}
	// with no platform to go by, internal is the safe reading
	return "internal", "no platform to go by, so the safe reading"
}

// ingressClass takes an IngressClass's patch, its ref and the object, and leaves out another platform's IngressClass
// the target's controller installs its own, and the Ingresses are moved to it
func (t *translator) ingressClass(p *Patch, ref string, o *unstructured.Unstructured) {
	ctl, _, _ := unstructured.NestedString(o.Object, "spec", "controller")
	// checking if another platform owns its controller, if not it stays
	if !t.foreign(t.m.IngressControllerOwners(ctl)) {
		return
	}
	p.Delete = true
	p.Why = append(p.Why, fmt.Sprintf("controller %s isn't on %s: its own Ingress controller brings its class, and the Ingresses move to it", ctl, t.tgt.Name))
}

// snapshotClass takes a VolumeSnapshotClass's patch, its ref and the object, and points a class of another platform's driver at the target's
// its parameters are the driver's own and go
// the original is recorded, so translating back restores its driver and parameters exactly
func (t *translator) snapshotClass(p *Patch, ref string, o *unstructured.Unstructured) {
	drv, _, _ := unstructured.NestedString(o.Object, "driver")
	// checking if its a translation within one cloud and the driver is the platform's own, if so it moves to the target variant's, sameSnapshotClass is in variant.go
	if t.from == t.to && slices.Contains(t.m.ProvisionerOwners(drv), t.to) {
		t.sameSnapshotClass(p, drv)
		return
	}
	// checking if another platform owns the driver and the target has a snapshot driver, if not the class stays
	if !t.foreign(t.m.ProvisionerOwners(drv)) || t.tgt.Translate.SnapshotDriver == "" {
		return
	}
	params, _, _ := unstructured.NestedStringMap(o.Object, "parameters")
	_, had := o.Object["parameters"]
	// invoking source to start from the original class, restored exactly on the way home, its in source.go
	orig, home := t.source(p, annotationsOf(o), "driver", drv, params)
	// checking if the translation goes back to the class's home platform, if so its original is restored, restore is defined in source.go
	if home {
		t.restore(p, orig, "/driver", "/parameters", had)
		return
	}
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/driver", Value: t.tgt.Translate.SnapshotDriver})
	// checking if the class had parameters, if so theyre removed
	if had {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/parameters"})
	}
	why := fmt.Sprintf("driver %s becomes %s, %s's block storage driver", drv, t.tgt.Translate.SnapshotDriver, t.tgt.Name)
	// checking if the original had parameters, if so the README says they go and come back on the way home
	if len(orig.Parameters) > 0 {
		why += fmt.Sprintf("; its parameters (%s) were %s's own and go, and translating back to %s restores them", formatParams(orig.Parameters), orig.Value, t.platformName(orig.Platform))
	}
	p.Why = append(p.Why, why)
}

// annotationsOf takes an object and gives back its annotations as they are in it, nil when it has none
func annotationsOf(o *unstructured.Unstructured) map[string]any {
	ann, _, _ := unstructured.NestedMap(o.Object, "metadata", "annotations")
	return ann
}

// secretProviderClass takes a SecretProviderClass's patch, its ref and the object, and converts it to the target's provider, keeping its secret names, with the target's own settings left to fill in
// secret stores are a commodity, so the class stays a SecretProviderClass
// SetDrift never copies the values, you put them in the target's secret manager
func (t *translator) secretProviderClass(p *Patch, ref string, o *unstructured.Unstructured) {
	prov, _, _ := unstructured.NestedString(o.Object, "spec", "provider")
	owners := t.m.SecretStoreProviderOwners(prov)
	owners = append(owners, t.m.SecretProviderClassOwners(prov)...)
	// checking if another platform owns the provider, if not the class stays
	if !t.foreign(owners) {
		return
	}
	// checking if the target's cloud has a secret manager SetDrift can write for, if not the class stays as it is
	c := t.m.CloudOf(t.to)
	if c == nil || secretFormats[c.SecretManager.Format] == nil {
		return
	}
	sm := &c.SecretManager
	params, _, _ := unstructured.NestedStringMap(o.Object, "spec", "parameters")
	// invoking source to start from the original class, so names renamed for one cloud come back as they were, its in source.go
	orig, home := t.source(p, annotationsOf(o), "provider", prov, params)
	// checking if the translation goes back to the class's home platform, if so its original is restored, restore is defined in source.go
	if home {
		t.restore(p, orig, "/spec/provider", "/spec/parameters", true)
		return
	}
	params = orig.Parameters
	// invoking secretNames to read the secret names the class names, whichever provider wrote them, its defined below
	names := secretNames(params)
	// renaming them for the target's rules, Azure Key Vault allows letters, digits and dashes, Google Secret Manager underscores too, neither a slash
	var renamed []string
	// going through each name
	for i, n := range names {
		// invoking secretName and checking if the target's rules, from its cloud's YAML, change the name, if so its renamed, its defined below
		if nn := secretName(sm, n); nn != n {
			renamed = append(renamed, n+" as "+nn)
			names[i] = nn
		}
	}
	// checking if any were renamed, if so its said in a note
	if len(renamed) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s's secret manager doesn't allow these names, so they're renamed: %s", ref, clouds(t.m, []platform.Distribution{t.to}), strings.Join(renamed, ", ")))
	}
	newProv := sm.Provider
	newParams := map[string]any{}
	// starting from the target secret manager's own parameters
	for k, v := range sm.Parameters {
		newParams[k] = v
	}
	// invoking the cloud's format to name the secrets as its provider reads them, theyre in strategies.go
	secretFormats[sm.Format](names, newParams)
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/provider", Value: newProv}, Op{Op: "replace", Path: "/spec/parameters", Value: newParams})
	p.Why = append(p.Why, fmt.Sprintf("provider %s becomes %s, keeping its secret names (%s)", prov, newProv, strings.Join(names, ", ")))
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: put the secrets %s in %s's secret manager yourself (SetDrift never copies secret values), and fill in the values in angle brackets in the overlay's kustomization.yaml", ref, strings.Join(names, ", "), clouds(t.m, []platform.Distribution{t.to})))
}

// secretNames takes a SecretProviderClass's parameters and reads the secret names they name, from AWS's objects, Azure's objects array or Google Cloud's secrets
func secretNames(params map[string]string) []string {
	var names []string
	// add takes a name from any of the formats and keeps it once
	add := func(n string) {
		// keeping the last path segment of a resource name or ARN, the secret's own name
		// checking if its a Google Cloud resource name, if so the name follows /secrets/
		if i := strings.Index(n, "/secrets/"); i >= 0 {
			n = strings.SplitN(n[i+len("/secrets/"):], "/", 2)[0]
		}
		// checking if its an AWS ARN, if so the name follows its secret segment
		if i := strings.LastIndex(n, ":secret:"); i >= 0 {
			n = n[i+len(":secret:"):]
		}
		// checking if theres a name and its not listed yet
		if n != "" && !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	var list []map[string]any
	// checking if objects parses as AWS's list, if so each objectName is a secret
	if yaml.Unmarshal([]byte(params["objects"]), &list) == nil {
		// adding each objectName
		for _, it := range list {
			add(fmt.Sprint(it["objectName"]))
		}
	}
	var az struct {
		Array []string `json:"array"`
	}
	// checking if objects parses as Azure's array, if so each item holds an objectName
	if yaml.Unmarshal([]byte(params["objects"]), &az) == nil {
		// going through the array's items
		for _, it := range az.Array {
			var m map[string]any
			// checking if this item parses
			if yaml.Unmarshal([]byte(it), &m) == nil {
				add(fmt.Sprint(m["objectName"]))
			}
		}
	}
	var gcp []map[string]any
	// checking if secrets parses as Google Cloud's list, if so each resourceName is a secret
	if yaml.Unmarshal([]byte(params["secrets"]), &gcp) == nil {
		// adding each resourceName
		for _, it := range gcp {
			add(fmt.Sprint(it["resourceName"]))
		}
	}
	// checking if no name was found, if so a placeholder stands in for the user to fill
	if len(names) == 0 {
		names = []string{"<secret name>"}
	}
	return names
}

// secretName takes a secret manager and a secret name and renames it for that manager, every character it doesnt allow becomes a dash, a placeholder stays as it is
func secretName(sm *capability.SecretManager, n string) string {
	// checking if its the placeholder, if so its kept
	if n == "<secret name>" {
		return n
	}
	return sm.SecretName(n)
}

// listYAML takes names and a function that makes each an item, and writes the list as the YAML string a SecretProviderClass parameter holds
func listYAML(names []string, item func(string) map[string]any) string {
	var l []any
	// making an item for each name
	for _, n := range names {
		l = append(l, item(n))
	}
	// the error is dropped, marshalling maps, strings and slices cant fail
	b, _ := yaml.Marshal(l)
	return string(b)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
