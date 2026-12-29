// translates the classes and Ingresses that name another platform's controller or driver, Ingress, IngressClass, VolumeSnapshotClass and SecretProviderClass

package translate

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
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
	// checking if the mode takes the target's defaults, if so its controller's default exposure is written, targetExposure is in modes.go
	if t.mode == ModeTargetDefaults {
		exp, source = t.targetExposure("ingress-exposure/"+qualified(o), ref, exp, tgt.Default, o.Object)
		if exp == "" {
			return
		}
	}
	// checking if its internal and the target's controller only offers public Ingresses, if so the user decides
	if exp == "internal" && tgt.InternalUnsupported {
		what := fmt.Sprintf("%s is an internal Ingress (%s), and translate writes %s's public Ingress class (%s). %s can serve a private Ingress only through a controller you set up first, like Application Gateway for Containers' azure-alb-internal, an internal application routing controller or the Application Gateway Ingress Controller's private IP. equivalent makes it public on %s, so restrict who can reach it yourself; leave-out leaves it for you to put behind a private controller of your own", ref, source, t.tgt.Name, tgt.ClassName, t.tgt.Name, t.tgt.Name)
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

// ingressExposure takes an Ingress's class and annotations and reads its exposure on the platform its class belongs to, and says what it went by, invoking IngressExposure, its defined in pkg/capability/readers.go
func (t *translator) ingressExposure(cls string, ann map[string]string) (exposure, source string) {
	return t.m.IngressExposure(cls, ann)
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
// its parameters are the driver's own and go, a target profile from the source's export brings them back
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
	// invoking dropRecord to remove the record an earlier version kept on the class, its defined in source.go
	t.dropRecord(p, annotationsOf(o))
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/driver", Value: t.tgt.Translate.SnapshotDriver})
	// checking if the class had parameters, if so theyre removed
	if had {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/parameters"})
	}
	why := fmt.Sprintf("driver %s becomes %s, %s's block storage driver", drv, t.tgt.Translate.SnapshotDriver, t.tgt.Name)
	// checking if the class had parameters, if so the README says they go, and what brings them back
	if len(params) > 0 {
		why += fmt.Sprintf("; its parameters (%s) were %s's own and go, a target profile from this export (setdrift target-profile) brings them back", formatParams(params), drv)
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
	// invoking dropRecord to remove the record an earlier version kept on the class, its defined in source.go
	t.dropRecord(p, annotationsOf(o))
	// invoking secretsOf to read the secrets the class mounts as its own provider reads them, its defined below
	format, objs := t.secretsOf(prov, params)
	// renaming them for the target's rules, Azure Key Vault allows letters, digits and dashes, Google Secret Manager underscores too, neither a slash
	// the files keep the source's names whatever the secret is called, so the app and the class's synced Secrets find them
	var renamed, said, unsplit []string
	for i := range objs {
		o := &objs[i]
		// invoking secretName and checking if the target's rules, from its cloud's YAML, change the name, if so its renamed, its defined below
		if nn := secretName(sm, o.Name); nn != o.Name {
			renamed = append(renamed, o.Name+" as "+nn)
			o.Name = nn
		}
		for _, w := range o.Said {
			said = append(said, o.Name+": "+w)
		}
		// a split the target's provider can't make, any split at all when it can't split by key
		unsplit = append(unsplit, o.Unsplit...)
		if !sm.JSONKeys {
			for _, k := range o.Keys {
				unsplit = append(unsplit, fmt.Sprintf("%s (key %s of %s)", k.File, k.Key, o.Name))
			}
		}
	}
	// checking if no secret was read, if so a placeholder stands in for the user to fill
	if len(objs) == 0 {
		objs = []secretObject{{Name: "<secret name>"}}
	}
	// checking if any were renamed, if so its said in a note
	if len(renamed) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s's secret manager doesn't allow these names, so they're renamed, their files keep their names: %s", ref, clouds(t.m, []platform.Distribution{t.to}), strings.Join(renamed, ", ")))
	}
	if len(said) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s", ref, strings.Join(said, "; ")))
	}
	// the source provider's own parameters, like AWS's region, which the target's provider doesn't read
	var dropped []string
	for _, k := range slices.Sorted(maps.Keys(params)) {
		if !slices.Contains(secretParams[format], k) && !strings.HasPrefix(k, "csi.storage.k8s.io/") {
			dropped = append(dropped, k+"="+params[k])
		}
	}
	// checking if some files are split out of a secret in a way the target's provider can't, if so the user decides
	if len(unsplit) > 0 {
		what := fmt.Sprintf("%s mounts these files split out of a secret: %s. %s's provider can't split a secret that way, so those files won't be there, and an app or a synced Secret (secretObjects) reading them fails. as-is mounts each whole secret and every file the target's provider can split, and leaves out only those files, for you to change what reads them; leave-out leaves the class out, and Pods mounting it won't start",
			ref, strings.Join(unsplit, ", "), clouds(t.m, []platform.Distribution{t.to}))
		switch t.decide(Decision{Feature: "secret-files/" + qualified(o), What: what, Options: []string{AsIs, LeaveOut}, Basis: Fingerprint(o.Object)}) {
		case LeaveOut:
			p.Delete = true
			p.Why = append(p.Why, "left out, as decided: "+what)
			return
		case AsIs:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the files %s aren't mounted on %s, as decided: change what reads them", ref, strings.Join(unsplit, ", "), t.tgt.Name))
		default:
			// undecided, the class is written as as-is writes it, for the user's choice to settle
		}
	}
	newProv := sm.Provider
	newParams := map[string]any{}
	// starting from the target secret manager's own parameters
	for k, v := range sm.Parameters {
		newParams[k] = v
	}
	// invoking the cloud's format to name the secrets as its provider reads them, a JSON key written only where the target's provider reads one, theyre in secretfiles.go
	if modes := secretFormats[sm.Format](objs, newParams, sm.JSONKeys); len(modes) > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s's provider doesn't take these files' permissions, so they get its default: %s", ref, clouds(t.m, []platform.Distribution{t.to}), strings.Join(modes, ", ")))
	}
	// checking if the written class has values in angle brackets, if so the notes say to fill them in, a target whose class has none isn't told to
	fill := slices.ContainsFunc(slices.Collect(maps.Values(newParams)), func(v any) bool {
		s, _ := v.(string)
		return placeholder.MatchString(s)
	})
	dst := clouds(t.m, []platform.Distribution{t.to})
	if len(dropped) > 0 {
		how := "set on the class what the target's provider needs in their place"
		if fill {
			how = "set what the target needs in the values in angle brackets"
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the source provider's settings %s don't carry over to %s's provider, %s", ref, strings.Join(dropped, ", "), dst, how))
	}
	var names []string
	for _, so := range objs {
		names = append(names, so.Name)
	}
	p.Ops = append(p.Ops, Op{Op: "replace", Path: "/spec/provider", Value: newProv}, Op{Op: "replace", Path: "/spec/parameters", Value: newParams})
	p.Why = append(p.Why, fmt.Sprintf("provider %s becomes %s, keeping its secret names (%s) and the files it mounts them as", prov, newProv, strings.Join(names, ", ")))
	put := fmt.Sprintf("%s: put the secrets %s in %s's secret manager yourself (SetDrift never copies secret values)", ref, strings.Join(names, ", "), dst)
	if fill {
		put += ", and fill in the values in angle brackets in the overlay's kustomization.yaml"
	}
	t.r.Notes = append(t.r.Notes, put)
	// checking if the target's provider reads the mount's identity from somewhere translate doesn't write, if so its said where, from the cloud's YAML
	if sm.Identity != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s", ref, sm.Identity))
	}
}

// placeholder is a value in angle brackets, for the user to fill in
var placeholder = regexp.MustCompile(`<[^<>\n]+>`)

// secretsOf takes a class's provider and parameters and gives back the source cloud's format and the secrets it mounts, read by the cloud whose provider it is
// a provider no cloud's YAML names is read in each format in turn, the first that finds secrets answers
func (t *translator) secretsOf(prov string, params map[string]string) (string, []secretObject) {
	for _, c := range t.m.Clouds {
		if c.SecretManager.Provider == prov && secretReaders[c.SecretManager.Format] != nil {
			return c.SecretManager.Format, secretReaders[c.SecretManager.Format](params)
		}
	}
	for _, f := range []string{capability.SecretsAWSObjects, capability.SecretsAzureObjects, capability.SecretsGCPSecrets} {
		if objs := secretReaders[f](params); len(objs) > 0 {
			return f, objs
		}
	}
	return "", nil
}

// secretName takes a secret manager and a secret name and renames it for that manager, every character it doesnt allow becomes a dash, a placeholder stays as it is
func secretName(sm *capability.SecretManager, n string) string {
	// checking if its the placeholder, if so its kept
	if n == "<secret name>" {
		return n
	}
	return sm.SecretName(n)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
