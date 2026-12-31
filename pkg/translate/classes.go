// translates the classes and Ingresses that name another platform's controller or driver, Ingress, IngressClass, VolumeSnapshotClass and SecretProviderClass

package translate

import (
	"cmp"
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
// its class resolves through its IngressClass's controller, not its name, so an Ingress of any class another platform's controller serves moves, and one naming no class too when the source's own controller serves it
// its exposure is the one that controller gives it on the source, a setting the export can't show is a decision for the class, never a public default
// another platform's class and annotations go, those that configured its load balancer (certificates, health checks, WAF) are listed for the README
func (t *translator) ingress(p *Patch, ref string, o *unstructured.Unstructured) {
	ann := o.GetAnnotations()
	clsName, _, _ := unstructured.NestedString(o.Object, "spec", "ingressClassName")
	// the exposure on the source is undecided until its read or chosen below, the written Ingress is checked against it
	key := "Ingress/" + qualified(o)
	t.meant[key] = ""
	// invoking IngressServedBy for the controller that serves it on the source, its defined in pkg/capability/ingress.go
	s := t.m.IngressServedBy(o.Object, t.from, t.ingressFacts)
	var rd capability.IngressReading
	// asked counts the decisions so far, so those this Ingress raises can be told apart
	asked := len(t.r.Decisions)
	// what the target-access decision did, the object already reads as it left it, unknownSourceKeys is in access.go
	forced, tgtKeys := t.unknown.choice, t.unknown.gone
	// checking if its served by a controller that runs as a cloud add-on, like GKE's Ingress controller, if so it serves it only while the add-on is on
	// invoking IngressAddon for the add-on's state, its defined in pkg/capability/ingress.go
	switch addon := t.m.IngressAddon(s, t.from, t.ingressFacts); {
	// with the add-on off nothing on the source serves it
	case addon == capability.AddonOff:
		s = nil
	// without the cloud inventory the add-on can't be read, so a public reading isn't proven, and its a decision that writes it internal by default, internal is internal either way
	// public is kept only when the source proves it, ingress-gce serves class gce as external only while the add-on runs it
	// https://github.com/kubernetes/ingress-gce/blob/17c783d49d20/pkg/utils/common/common.go
	// within one cloud the Ingress stays as it is, so theres nothing to decide
	case addon == capability.AddonUnknown && t.foreign([]platform.Distribution{s.Platform}):
		// invoking ReadIngressExposure for what it is while the add-on is on, its defined in pkg/capability/ingress.go
		if on := t.m.ReadIngressExposure(s, o.Object, t.ingressFacts); on.Exposure == "external" {
			what := fmt.Sprintf("%s is external (%s) only while the cluster's %s add-on runs %s's Ingress controller, and an export without --cloud doesn't show the add-on, so it isn't proven public. It's written internal on %s by default. Choose external if the add-on is on and it should be reachable from the internet", ref, on.By, s.Reader.Addon, t.sourceName(), t.tgt.Name)
			exp := t.decide(Decision{Feature: "ingress-exposure/" + qualified(o), What: what, Options: []string{Internal, External}, Default: Internal, Basis: Fingerprint(o.Object)})
			if exp == "" {
				return
			}
			by := "your decision for " + qualified(o)
			if d := t.r.Decisions[len(t.r.Decisions)-1]; d.Choose == "" {
				by = "internal by default, its add-on not shown, " + on.By
			}
			rd = capability.IngressReading{Exposure: exp, By: by}
		}
	}
	cls := "(none)"
	// the class it's served by, named by annotation or IngressClass, for the README
	if s != nil && s.Class != "" {
		cls = s.Class
	}
	switch {
	// checking if the target-access decision keeps it internal, if so that's its exposure, whatever class or controller it names, so it moves to the target's class written internal
	case forced == Internal:
		rd = capability.IngressReading{Exposure: Internal}
	// checking if it names no class, no source controller is shown to serve it, and the target serves such an Ingress as public, if so the user decides, never left to the target's default
	case s == nil && clsName == "" && ann["kubernetes.io/ingress.class"] == "" && t.from != t.tgt.Distribution && t.classlessPublic():
		// invoking classlessExposure for the decision, its defined below
		exp := t.classlessExposure(ref, o)
		if exp == "" {
			return
		}
		rd = capability.IngressReading{Exposure: exp, By: "your decision for " + qualified(o)}
	// checking if another platform's controller serves it, a self-managed one like nginx or traefik comes over as it is
	case rd.Exposure != "":
	case s == nil || !t.foreign([]platform.Distribution{s.Platform}):
		// it comes over as it is, so its source exposure is read where its checked
		delete(t.meant, key)
		// invoking variantUnsupported for what the target variant's own controller wouldn't read, its defined in access.go
		t.variantUnsupported(p, ref, o, s)
		return
	default:
		// invoking ReadIngressExposure to read whether its internal or external by that controller's rules, its defined in pkg/capability/ingress.go
		rd = t.m.ReadIngressExposure(s, o.Object, t.ingressFacts)
	}
	exp, source := rd.Exposure, rd.By
	// internal, the target-access default, keeps it internal whatever the keys say
	kept := ann
	if forced == Internal {
		exp, source = Internal, "your decision on "+t.tgt.Name+"'s own keys, from an export that doesn't say its cloud"
	}
	// checking if it can't be read for certain, if so the user decides for its class, never by a guess
	if exp == "" {
		// invoking askExposure for the group's or the class's decision, its defined below
		// a group's or class's decision asked for another Ingress holds this one too
		if exp = t.askExposure(rd); exp == "" {
			t.pending[key] = true
			return
		}
		subject := rd.Subject
		if subject == "" {
			subject = "class " + strings.TrimPrefix(rd.Key, capability.IngressClassFeature)
		}
		source = "your decision for " + subject
	}
	tgt := t.tgt.Translate.Ingress
	// checking if the mode takes the target's defaults, if so its controller's default exposure is written, targetExposure is in modes.go
	if t.mode == ModeTargetDefaults && forced != Internal {
		exp, source = t.targetExposure("ingress-exposure/"+qualified(o), ref, exp, tgt.Default, o.Object)
		if exp == "" {
			return
		}
	}
	// invoking ingressAccess, ingressHTTPS and ingressBackend for who it lets in, whether it refuses plain HTTP and how its backends are reached, theyre defined in access.go
	was := exp
	exp, accessAnn, gone := t.ingressAccess(p, ref, o, s, exp)
	if gone || exp == "" {
		return
	}
	// checking if the decision dropped the target's own source ranges, if so their CIDRs are kept, as narrow as the source's own ranges allow, invoking intersectRanges, its defined in access.go
	// ranges that let in no address in common carry nothing the source surely allowed, so the user picks, with no default, invoking disjointRanges, its defined in access.go
	if k := tgt.SourceRanges; k != "" && tgtKeys[k] != "" {
		r, _ := capability.SplitValid(capability.SplitRanges(tgtKeys[k]))
		if cur, ok := accessAnn[k]; ok {
			if both := intersectRanges(r, capability.SplitRanges(cur)); len(both) > 0 {
				r = both
			} else if !t.disjointRanges(p, ref, "Ingress", o, k, r, capability.SplitRanges(cur)) {
				return
			}
		}
		if accessAnn == nil {
			accessAnn = map[string]string{}
		}
		accessAnn[k] = strings.Join(r, ",")
	}
	if exp != was {
		source = "your decision, " + t.tgt.Name + " can't narrow who connects as the source did"
	}
	// the target profile's internal class, for an internal Ingress on a target that names its class in the spec, only where the target's own controllers read it as internal, a profile class never makes one public
	// a target that names its class by annotation has an internal class of its own, the map's, which stands where the profile's isn't read as internal
	internalCls := ""
	if own := t.m.For(t.to).Translate.Ingress.InternalClass; exp == "internal" && tgt.InternalClass != "" && tgt.InternalClass != own {
		// invoking profileInternalClass, its defined below
		if internalCls = t.profileInternalClass(tgt.InternalClass, tgt.Internal); internalCls == "" {
			internalCls = own
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: the target profile's ingress.internalClass %s wasn't used, %s's own controllers don't read it as internal, and %s is internal", ref, tgt.InternalClass, t.tgt.Name, ref))
		}
	} else if exp == "internal" && !tgt.ClassAnnotation {
		internalCls = tgt.InternalClass
	}
	// checking if its internal and the target's controller only offers public Ingresses, with no internal class of the profile's, if so its left out where the source proves it internal and the user decides where it doesn't
	if exp == "internal" && tgt.InternalUnsupported && internalCls == "" {
		// invoking sourceProof, the one reading of the source's exposure, its defined in exposureoverride.go
		if proof, by := t.sourceProof(o, t.ingressFacts); proof == Internal || proof == exposureNone {
			p.Delete = true
			p.Why = append(p.Why, fmt.Sprintf("left out: it's internal on the source (%s), and %s's public Ingress class (%s) is all translate writes, so it stays off the internet. %s serves a private Ingress only through a controller you set up first, like Application Gateway for Containers' azure-alb-internal, an internal application routing controller or the Application Gateway Ingress Controller's private IP. Name a private class in the target profile's ingress.internalClass, like azure-alb-internal, to move it there", by, t.tgt.Name, tgt.ClassName, t.tgt.Name))
			return
		}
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
	t.meant[key] = exp
	// invoking personChose for an exposure a person answered, never a default or the mode, a class's or group's answer included, its defined in exposureoverride.go
	if t.personChose(asked) || rd.Key != "" && t.answered(rd.Key) {
		t.chose[key] = exp
	}
	httpsAnn, gone := t.ingressHTTPS(p, ref, o, s)
	if gone {
		return
	}
	backendAnn, httpsSvc := t.ingressBackend(o, s)
	var dropped []string
	// failing closed, on a known source only its own cloud's keys did anything, so every other cloud's Ingress key goes, the target's own included, and each is said as ignored
	// the target then gets only the keys written below from what the source's own controller did, invoking SourceIgnoredIngressKeys, its defined in pkg/capability/lbkeys.go
	ignored := t.m.SourceIgnoredIngressKeys(ann, t.from)
	if len(ignored) > 0 {
		what, them := "another cloud's Ingress annotation", "it"
		if len(ignored) > 1 {
			what, them = "other clouds' Ingress annotations", "them"
		}
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s (%s), which %s's own Ingress controllers ignored, so %s did nothing there and SetDrift didn't carry %s to %s", ref, what, strings.Join(ignored, ", "), t.sourceName(), them, them, t.tgt.Name))
	}
	// going through its annotations, sorted
	for _, k := range slices.Sorted(maps.Keys(kept)) {
		if slices.Contains(ignored, k) {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
			continue
		}
		// checking if its the class annotation or another platform's, if so its removed
		if k == "kubernetes.io/ingress.class" || t.foreign(t.m.IngressAnnotationOwners(k)) {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
			// checking if its a setting rather than the class or exposure, if so its listed as dropped
			// a key carried over as who it lets in, HTTPS only or its backends' protocol isn't dropped either
			if k != "kubernetes.io/ingress.class" && !t.exposureKey(k) && !handledIngressKey(s, k, httpsAnn != nil) {
				dropped = append(dropped, k)
			}
		}
	}
	// the IngressClassParams fields that only configured its load balancer are listed with the annotations, ReadParams is in pkg/capability/access.go
	if name, spec := t.paramsOf(s); spec != nil {
		dropped = append(dropped, capability.ReadParams(s.Reader, name, spec).Settings...)
	}
	// checking if the class is named in the spec, if so its removed there too
	if clsName != "" {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/spec/ingressClassName"})
	}
	want := map[string]string{}
	// checking if the target names its class by annotation, if so the class annotation is written for the exposure
	if tgt.ClassAnnotation {
		want["kubernetes.io/ingress.class"] = tgt.ExternalClass
		// checking if its internal, if so the internal class is used, the profile's only where its read as internal
		if exp == "internal" {
			want["kubernetes.io/ingress.class"] = cmp.Or(internalCls, tgt.InternalClass)
		}
		// otherwise the target class goes in the spec, with the exposure annotations
	} else {
		cls := tgt.ClassName
		if internalCls != "" {
			cls = internalCls
			p.Why = append(p.Why, fmt.Sprintf("class %s, the target profile's ingress.internalClass, which %s's own controllers read as internal", cls, t.tgt.Name))
		}
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/spec/ingressClassName", Value: cls})
		// checking if the target profile requires its ingress class, if so an object exception can't change it
		if t.profile != nil && t.profile.Target.Ingress != nil && t.profile.Target.Ingress.Required {
			t.require(p, "/spec/ingressClassName", "target.ingress requires "+cls)
		}
		want = tgt.External
		// checking if its internal, if so the internal annotations are used
		if exp == "internal" {
			want = tgt.Internal
		}
	}
	// the access, HTTPS and backend annotations go beside the exposure's, in a map of the Ingress's own, the platform's maps are shared
	want = maps.Clone(want)
	if want == nil {
		want = map[string]string{}
	}
	always := tgt.Always
	// invoking nodePortBackends, a target type of ip is written only when a backend isn't reached through node ports, its defined in access.go
	if t.nodePortBackends(o) {
		always = nil
	}
	for _, m := range []map[string]string{always, accessAnn, httpsAnn, backendAnn} {
		maps.Copy(want, m)
	}
	t.httpsSvc = append(t.httpsSvc, httpsSvc...)
	if !tgt.ClassAnnotation {
		t.ingressMoved = true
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

// handledIngressKey tells if an Ingress annotation is one the controller serving it reads for who it lets in, HTTPS only or its backends, which a translation carries over or asks about rather than drops
// the HTTPS keys count only when it was HTTPS only, otherwise a listener setting is still for the user to carry over, and a certificate always is
func handledIngressKey(s *capability.IngressServed, k string, https bool) bool {
	if s == nil || s.Reader == nil {
		return false
	}
	r := s.Reader
	// an annotation of its family no list reads was asked about as an access control, Unread is in pkg/capability/ingress.go
	if r.Unread(k) || capability.IsAccessKey(r.Access, k) || (https && slices.ContainsFunc(r.HTTPS, func(h capability.HTTPSKey) bool { return h.Key == k && h.AloneHTTPS == "" })) || k == r.HealthCheckPath {
		return true
	}
	return r.BackendProtocol != nil && r.BackendProtocol.Annotation == k
}

// classlessPublic tells if the target's own controller serves an Ingress that names no class as external, like GKE's ingress-gce
// https://github.com/kubernetes/ingress-gce/blob/v1.44.3/pkg/utils/utils.go#L339-L344
func (t *translator) classlessPublic() bool {
	for _, r := range t.tgt.Translate.Ingress.Controllers {
		if r.Classless == "external" {
			return true
		}
	}
	return false
}

// classlessExposure takes an Ingress's ref and the object, one that names no class and that no controller the export shows serves on the source, and gives back the exposure the user chose, empty while its undecided
// a source controller may still serve it by a setting the export can't show, like the AWS Load Balancer Controller's --ingress-class flag left empty, so its intent may be internal
// https://github.com/kubernetes-sigs/aws-load-balancer-controller/blob/v3.8.0/pkg/ingress/group_loader.go#L265
func (t *translator) classlessExposure(ref string, o *unstructured.Unstructured) string {
	what := fmt.Sprintf("%s names no class, and no controller the export shows serves it on %s, though one may by a setting the export can't show. %s serves an Ingress with no class as external. Choose internal or external for it on %s. An internal Ingress must never become public by a guess", ref, t.sourceName(), t.tgt.Name, t.tgt.Name)
	return t.decide(Decision{Feature: "ingress-exposure/" + qualified(o), What: what, Options: []string{Internal, External}, Basis: Fingerprint(o.Object)})
}

// askExposure takes the reading of an Ingress whose exposure can't be read for certain, and gives back the exposure the user chose, empty while its undecided
// its asked once per key, an AWS Load Balancer Controller IngressGroup, whose members share one load balancer, or a class, whose controller-wide setting the export can't show
// every reason is said, and what it went by, the group's members, classes and params or the class and its controller, is the basis, so a change to any asks again
func (t *translator) askExposure(rd capability.IngressReading) string {
	if x, ok := t.classAsked[rd.Key]; ok {
		return x
	}
	why := strings.Join(rd.Why, ". ")
	var what string
	isGroup := strings.HasPrefix(rd.Key, capability.IngressGroupFeature)
	// the reading names what it's for, an IngressGroup, or an Ingress of its own implicit group
	subject := rd.Subject
	switch {
	case rd.Shown && isGroup:
		what = fmt.Sprintf("%s. So there's nothing to carry over yet. Fix it on the source, or choose internal or external for %s on %s. An internal Ingress must never become public by a guess", why, subject, t.tgt.Name)
	case isGroup:
		what = fmt.Sprintf("The exposure of %s (%s) can't be read for certain. %s. Choose internal or external for it on %s. An internal Ingress must never become public by a guess", subject, rd.By, why, t.tgt.Name)
	default:
		cls := strings.TrimPrefix(rd.Key, capability.IngressClassFeature)
		by := ""
		if rd.By != "class "+cls && rd.By != "" {
			by = " (" + rd.By + ")"
		}
		what = fmt.Sprintf("Ingresses of class %s%s have an exposure the export can't show. %s. Choose internal or external for them on %s. An internal Ingress must never become public by a guess", cls, by, why, t.tgt.Name)
	}
	ingressFeature := rd.Key
	x := t.decide(Decision{Feature: ingressFeature, What: what, Options: []string{Internal, External}, Basis: Fingerprint(rd.Basis)})
	t.classAsked[rd.Key] = x
	return x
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

// ingressParams takes an object's patch and the object, and leaves out another platform's IngressClassParams, giving back whether it did
// its Ingresses move to the target's class, and what it said about them, their exposure and who they let in, is read off it first
func (t *translator) ingressParams(p *Patch, o *unstructured.Unstructured) bool {
	gvk := o.GroupVersionKind()
	// a FrontendConfig of another platform's controller is read field by field off the Ingresses naming it, so it goes the same way, frontendConfigKind is in access.go
	if t.frontendConfigKind(gvk.Group, gvk.Kind) && t.foreign(t.m.GroupOwners(gvk.Group)) {
		p.Delete = true
		p.Why = append(p.Why, fmt.Sprintf("left out: %s's controller isn't on %s, the Ingresses naming it had its redirect read off it, its other settings noted", gvk.Group, t.tgt.Name))
		return true
	}
	if gvk.Kind != "IngressClassParams" || !t.foreign(t.m.GroupOwners(gvk.Group)) {
		return false
	}
	// checking if a platform's Ingress controller reads params of this group, if not its another kind of object
	if !slices.ContainsFunc(t.m.Platforms, func(pl capability.Platform) bool {
		return slices.ContainsFunc(pl.Translate.Ingress.Controllers, func(r capability.IngressReader) bool { return slices.Contains(r.Params, gvk.Group) })
	}) {
		return false
	}
	p.Delete = true
	p.Why = append(p.Why, fmt.Sprintf("left out: %s's controller isn't on %s, its Ingresses move to %s's class, their exposure and who they let in read off it first", gvk.Group, t.tgt.Name, t.tgt.Name))
	return true
}

// ingressClass takes an IngressClass's patch, its ref and the object, and leaves out another platform's IngressClass
// the target's controller installs its own, and the Ingresses are moved to it
func (t *translator) ingressClass(p *Patch, ref string, o *unstructured.Unstructured) {
	ctl, _, _ := unstructured.NestedString(o.Object, "spec", "controller")
	// checking if another platform owns its controller, by its readers or its markers, if not it stays, IngressControllerPlatforms is in pkg/capability/ingress.go
	if !t.foreign(t.m.IngressControllerPlatforms(ctl)) {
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

// profileInternalClass takes the target profile's internal Ingress class and the internal annotations written beside it, and gives it back when the target's own controllers read an Ingress of it as internal, empty when they don't
func (t *translator) profileInternalClass(cls string, internal map[string]string) string {
	ann := map[string]any{}
	for k, v := range internal {
		ann[k] = v
	}
	ing := map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "metadata": map[string]any{"annotations": ann}, "spec": map[string]any{"ingressClassName": cls}}
	// invoking ExposureProof with the target as the cluster, its controllers' own reading of the class, its defined in pkg/capability/exposureproof.go
	if x, _ := t.m.ExposureProof(ing, t.to, capability.Components{}, capability.NewIngressFacts(nil)); x == Internal {
		return cls
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
