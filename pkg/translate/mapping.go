// the target profile's map and objects parts: a source value's target value, and exceptions for one object
// the ladder, read from the top, the first layer that answers wins: a flag, a decision, objects, map, target, the mode, then the capability map
// required: true on a target value always wins, a map entry that disagrees stops the translation, naming both

package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/shellmd"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/targetprofile"
)

// stop records something in the target profile that can't be applied, the translation stops with all of them
func (t *translator) stop(format string, a ...any) {
	t.stops = append(t.stops, fmt.Sprintf(format, a...))
}

// require records that a required target value wrote the op at a path of a patch, what requires it says which
func (t *translator) require(p *Patch, path, why string) {
	t.required[patchKey(*p)+path] = why
}

// decided gives back the earlier choice for a feature in translate-decisions.yaml, empty when it has none
func (t *translator) decided(feature string) string {
	return t.chosen[feature].Choose
}

// classParams reads a StorageClass's provisioner and parameters
func classParams(c map[string]any) (string, map[string]string) {
	prov, _ := c["provisioner"].(string)
	params := map[string]string{}
	if pm, ok := c["parameters"].(map[string]any); ok {
		for k, v := range pm {
			params[k] = fmt.Sprint(v)
		}
	}
	return prov, params
}

// mappedClass takes a source StorageClass and applies the target profile's map entry for it, and tells if that answered for the class
// a class name moves its claims to that class, which the target already has, keep has the profile's class for its tier not take its claims
func (t *translator) mappedClass(p *Patch, ref string, c map[string]any) bool {
	// checking if the profile's map names this class, if not the next layer answers
	if t.profile == nil {
		return false
	}
	to, ok := t.profile.Map.StorageClasses[p.Name]
	if !ok {
		return false
	}
	t.used["storageClasses/"+p.Name] = true
	// checking if translate-decisions.yaml answers first, a decision comes before the profile
	if ch := t.decided("storage/" + qualifiedName(p)); ch != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s's choice for it, %s, comes before the target profile's map.storageClasses, which says %s", ref, DecisionsFile, ch, to))
		return false
	}
	prov, params := classParams(c)
	tier, src := t.tierOf(prov, params)
	// checking if the target requires a class for this tier and the map says another, if so the translation stops naming both
	if req := t.profile.Target.Storage[tier]; req.Required && req.Class != "" && to != req.Class && (to != targetprofile.Keep || p.Name != req.Class) {
		t.stop("map.storageClasses.%s says %s, but target.storage.%s requires %s", p.Name, to, tier, req.Class)
		return true
	}
	if to == targetprofile.Keep {
		t.keepClass[p.Name] = true
		p.Why = append(p.Why, "the target profile's map keeps this class, so the profile's class for its tier doesn't take its claims")
		return false
	}
	var iops, thr int
	if src != nil {
		iops, thr, _ = perfOf(src, params)
	}
	t.moveClass(p, ref, to, fmt.Sprintf("left out: the target profile's map moves its claims to %s, which the target already has", to), src, params, iops, thr)
	// checking if its parameters conflict, like skuName and skuname set to different SKUs, if so its kind of storage can't be read and it may have kept its disks in several zones, so thats asked, conflictZones is below
	if src == nil && capability.Conflicting(params) {
		t.conflictZones(p, ref, to, params)
	}
	return true
}

// mappedIdentity takes a ServiceAccount and applies the target profile's map entry for it, and tells if that answered for it
// keep keeps its other cloud's identity, none leaves it out, anything else is the target cloud's identity it gets
func (t *translator) mappedIdentity(p *Patch, ref string, o *unstructured.Unstructured) bool {
	// checking if the profile's map names this ServiceAccount, if not the next layer answers
	if t.profile == nil {
		return false
	}
	key := o.GetNamespace() + "/" + o.GetName()
	to, ok := t.profile.Map.Identities[key]
	if !ok {
		return false
	}
	t.used["identities/"+key] = true
	// checking if translate-decisions.yaml answers first, a decision comes before the profile
	if ch := t.decided("identity/" + qualified(o)); ch != "" {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s: %s's choice for it, %s, comes before the target profile's map.identities, which says %s", ref, DecisionsFile, ch, to))
		return false
	}
	// the identity annotations of another cloud it carries
	var foreign []string
	for _, k := range slices.Sorted(maps.Keys(o.GetAnnotations())) {
		if t.foreign(t.m.ServiceAccountAnnotationOwners(k)) {
			foreign = append(foreign, k)
		}
	}
	switch to {
	case targetprofile.Keep:
		for _, k := range foreign {
			// invoking keepIdentity to keep it as keep-source does, its defined in translate.go
			t.keepIdentity(ref, o, k)
		}
		return true
	case targetprofile.None:
		for _, k := range foreign {
			p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
			p.Why = append(p.Why, fmt.Sprintf("its identity %s is left out: the target profile's map gives it none", k))
		}
		return true
	}
	cl := t.m.Cloud(t.tgt.Cloud)
	if cl == nil {
		return false
	}
	id := to
	// an IAM role named short, role/<name>, gets its ARN from the target's account
	if strings.HasPrefix(id, "role/") {
		id = "arn:aws:iam::" + t.profile.Target.Account + ":" + id
	}
	for _, k := range foreign {
		p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(k)})
	}
	// checking if it has annotations, if not the map of them is added with the identity
	if o.GetAnnotations() == nil {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{cl.Identity.Annotation: id}})
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(cl.Identity.Annotation), Value: id})
	}
	p.Why = append(p.Why, fmt.Sprintf("its identity is %s, %s's, as the target profile's map says", id, cl.Name))
	t.idTo[key] = id
	t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s gets %s identity %s from the target profile: have it trust the new cluster's OIDC issuer for this ServiceAccount before its Pods start", ref, cl.Name, id))
	return true
}

// labelPod takes a Pod or workload whose ServiceAccount the profile gave the target cloud's identity, and adds the label the cloud's webhook needs, where it needs one
func (t *translator) labelPod(o *unstructured.Unstructured, base []string, sa string) {
	cl := t.m.Cloud(t.tgt.Cloud)
	// checking if the ServiceAccount was given an identity and the cloud's webhook needs a label, Azure's does
	if _, ok := t.idTo[o.GetNamespace()+"/"+sa]; !ok || cl == nil || cl.Identity.PodLabel == "" {
		return
	}
	meta := append(append([]string{}, base[:len(base)-1]...), "metadata")
	labels, found, _ := unstructured.NestedStringMap(o.Object, append(meta, "labels")...)
	if labels[cl.Identity.PodLabel] == "true" {
		return
	}
	p := &t.r.Patches[t.patchOf(o)]
	path := pointer(append(meta, "labels"))
	if !found {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path, Value: map[string]any{cl.Identity.PodLabel: "true"}})
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: path + "/" + escape(cl.Identity.PodLabel), Value: "true"})
	}
	p.Why = append(p.Why, fmt.Sprintf("label %s added: %s's webhook gives the Pods their ServiceAccount's identity only with it", cl.Identity.PodLabel, t.tgt.Name))
}

// unusedNotes says which of the map's entries matched nothing in the export, a misspelled name shouldn't pass silently
func (t *translator) unusedNotes(objs []*unstructured.Unstructured) {
	if t.profile == nil {
		return
	}
	matched := registriesMatched(objs, t.profile.Map.Registries)
	for _, k := range slices.Sorted(maps.Keys(t.profile.Map.StorageClasses)) {
		if !t.used["storageClasses/"+k] {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the target profile's map.storageClasses.%s matches no StorageClass in the export", k))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(t.profile.Map.Identities)) {
		if !t.used["identities/"+k] {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the target profile's map.identities.%s matches no ServiceAccount in the export", k))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(t.profile.Map.NodePools)) {
		if !t.used["nodePools/"+k] {
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the target profile's map.nodePools.%s matches no node pool a Pod template selects", k))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(t.profile.Map.Registries)) {
		switch {
		case !matched[k]:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("the target profile's map.registries.%s matches no image in the export", k))
		case t.profile.Map.Registries[k] == targetprofile.Keep:
			t.r.Notes = append(t.r.Notes, fmt.Sprintf("images from %s aren't copied, the target profile's map keeps them: give the new cluster's nodes pull access to %s", k, k))
		}
	}
}

// registriesMatched takes the export's objects and the profile's map of registries, and tells which keys name the registry of an image its Pods use
func registriesMatched(objs []*unstructured.Unstructured, mapped map[string]string) map[string]bool {
	out := map[string]bool{}
	for _, o := range objs {
		base, ok := podSpecPath(o.GetKind())
		if !ok {
			continue
		}
		for _, field := range []string{"initContainers", "containers"} {
			cs, _, _ := unstructured.NestedSlice(o.Object, append(append([]string{}, base...), field)...)
			for _, c := range cs {
				// a null container is skipped, reading a nil map gives no image
				ctr, _ := c.(map[string]any)
				ref, _ := ctr["image"].(string)
				host, repo, _ := parseImage(ref)
				// invoking registryFor for the key naming the image's registry, its defined in images.go
				if key, _, ok := registryFor(mapped, host, repo); host != "" && ok {
					out[key] = true
				}
			}
		}
	}
	return out
}

// applyObjects applies the target profile's objects part, last, so its exceptions win over every layer below them
func (t *translator) applyObjects(objs []*unstructured.Unstructured) {
	if t.profile == nil {
		return
	}
	for _, key := range slices.Sorted(maps.Keys(t.profile.Objects)) {
		ex := t.profile.Objects[key]
		o := findObject(objs, key)
		// checking if the export has the object, a misspelled name stops the translation, nothing is guessed
		if o == nil {
			t.stop("objects.%s: the export has no such object", key)
			continue
		}
		p := &t.r.Patches[t.patchOf(o)]
		// checking if the translation leaves the object out, if so theres nothing to set or keep on it
		if p.Delete {
			// an exposed object the source proves internal, left out to keep it off the internet, isn't stopped for, the entry can't make it public, so its refused with a note
			// invoking sourceProof, its defined in exposureoverride.go
			if x, _ := t.sourceProof(o, t.ingressFacts); (isService(o) || isIngress(o) || isGateway(o)) && (x == Internal || x == exposureNone) {
				t.r.Notes = append(t.r.Notes, fmt.Sprintf("objects.%s was refused: the translation leaves it out to keep it off the internet, %s", key, p.Why[len(p.Why)-1]))
				continue
			}
			t.stop("objects.%s: the translation leaves it out, so there is no field to set or keep: %s", key, p.Why[len(p.Why)-1])
			continue
		}
		for _, path := range ex.Keep {
			// invoking keepPath to keep the field as in the source, its defined below
			t.keepPath(p, o, key, path)
		}
		for _, path := range slices.Sorted(maps.Keys(ex.Set)) {
			// invoking setPath to set the field, its defined below
			t.setPath(p, o, key, path, ex.Set[path])
		}
	}
}

// findObject gives back the export's object a key names, Kind/namespace/name or Kind/name, nil when there's none
func findObject(objs []*unstructured.Unstructured, key string) *unstructured.Unstructured {
	parts := strings.Split(key, "/")
	ns, name := "", parts[len(parts)-1]
	if len(parts) == 3 {
		ns = parts[1]
	}
	for _, o := range objs {
		if o.GetKind() == parts[0] && o.GetNamespace() == ns && o.GetName() == name {
			return o
		}
	}
	return nil
}

// freeKeys are the fields whose keys are free-form and may hold dots, like an annotation's, so in a dotted path everything after one is a single key
var freeKeys = map[string]bool{"annotations": true, "labels": true, "parameters": true, "nodeSelector": true, "matchLabels": true, "data": true, "stringData": true}

// PathSegments splits a target profile's dotted path into its keys, as translate reads them, everything after a free-form field, like annotations, is one key
func PathSegments(path string) []string { return pathSegments(path) }

// pathSegments splits a dotted path into its keys, everything after a free-form field, like annotations, is one key
func pathSegments(path string) []string {
	parts := strings.Split(path, ".")
	var out []string
	for i, part := range parts {
		out = append(out, part)
		if freeKeys[part] && i+1 < len(parts) {
			return append(out, strings.Join(parts[i+1:], "."))
		}
	}
	return out
}

// pointer writes keys as a JSON pointer, like /metadata/annotations/example.com~1x
func pointer(segs []string) string {
	var b strings.Builder
	for _, s := range segs {
		b.WriteString("/" + escape(s))
	}
	return b.String()
}

// sourceDepth takes an object and a path's keys, and gives back how many of the keys, from the first, the object has as maps
// ok is false when the path goes through something that isnt a map, like a list, which set and keep don't reach
func sourceDepth(obj map[string]any, segs []string) (int, bool) {
	cur := obj
	for k := 0; k < len(segs)-1; k++ {
		v, has := cur[segs[k]]
		if !has {
			return k, true
		}
		m, isMap := v.(map[string]any)
		if !isMap {
			return k, false
		}
		cur = m
	}
	return len(segs) - 1, true
}

// withField takes a map an op writes whole, and gives back a copy with the field at the keys set to val, or taken out when has is false
func withField(m map[string]any, segs []string, val any, has bool) map[string]any {
	cp := maps.Clone(m)
	if cp == nil {
		cp = map[string]any{}
	}
	if len(segs) == 1 {
		if has {
			cp[segs[0]] = val
		} else {
			delete(cp, segs[0])
		}
		return cp
	}
	child, _ := cp[segs[0]].(map[string]any)
	// checking if theres nothing to keep under a field the op doesnt write, if so the op stays as it is
	if child == nil && !has {
		return cp
	}
	cp[segs[0]] = withField(child, segs[1:], val, has)
	return cp
}

// nest takes keys and a value, and gives back the value inside maps by those keys, the value itself for no keys
func nest(segs []string, val any) any {
	for i := len(segs) - 1; i >= 0; i-- {
		val = map[string]any{segs[i]: val}
	}
	return val
}

// rewrite takes a patch and a path's keys, and gives back its ops with what the layers below wrote at the path taken out and what they wrote whole above it given val
// written tells if an op above the path now holds val, ok is false when an op removes a field above it, which the translation stops on
// required is what requires a value the exception would change, empty when nothing does
func (t *translator) rewrite(p *Patch, segs []string, val any, has bool) (ops []Op, written, ok bool, required string) {
	ptr := pointer(segs)
	ok = true
	for _, op := range p.Ops {
		switch {
		// what a layer below wrote at the path or under it goes, the object's exception wins, unless a required target value wrote it
		case op.Path == ptr || strings.HasPrefix(op.Path, ptr+"/"):
			if why, req := t.required[patchKey(*p)+op.Path]; req && (!has || op.Path != ptr || fmt.Sprint(op.Value) != fmt.Sprint(val)) {
				required = why
			}
			continue
		case strings.HasPrefix(ptr, op.Path+"/"):
			m, isMap := op.Value.(map[string]any)
			// checking if the op removes the field the path is in, or writes something that isnt a map, if so the exception can't apply
			if op.Op == "remove" || !isMap {
				ok = false
				break
			}
			op.Value = withField(m, segs[len(strings.Split(op.Path, "/"))-1:], val, has)
			written = true
		}
		ops = append(ops, op)
	}
	return ops, written, ok, required
}

// keepPath takes an object's patch and a path the profile keeps, and leaves the field as in the source
func (t *translator) keepPath(p *Patch, o *unstructured.Unstructured, key, path string) {
	segs := pathSegments(path)
	// checking if the path reaches the field through maps only
	depth, ok := sourceDepth(o.Object, segs)
	if !ok {
		t.stop("objects.%s: keep %s goes through a list, which keep doesn't reach", key, path)
		return
	}
	val, has := any(nil), false
	if depth == len(segs)-1 {
		parent, _, _ := unstructured.NestedMap(o.Object, segs[:depth]...)
		if depth == 0 {
			parent = o.Object
		}
		val, has = parent[segs[depth]]
	}
	before := len(p.Ops)
	ops, written, ok, required := t.rewrite(p, segs, val, has)
	switch {
	case required != "":
		t.stop("objects.%s keeps %s, but %s", key, path, required)
		return
	case !ok:
		t.stop("objects.%s: keep %s, but the translation removes or replaces what holds it", key, path)
		return
	}
	p.Ops = ops
	// checking if a layer below changed the field, if so its said it stays as in the source
	if written || len(ops) < before {
		p.Why = append(p.Why, fmt.Sprintf("%s kept as in the source, as the target profile's objects says", path))
	}
}

// setPath takes an object's patch, a path and the value the profile sets there, and writes it over whatever a layer below wrote
func (t *translator) setPath(p *Patch, o *unstructured.Unstructured, key, path string, val any) {
	segs := pathSegments(path)
	// checking if the path reaches the field through maps only
	depth, ok := sourceDepth(o.Object, segs)
	if !ok {
		t.stop("objects.%s: set %s goes through a list, which set doesn't reach", key, path)
		return
	}
	before := len(p.Ops)
	ops, written, ok, required := t.rewrite(p, segs, val, true)
	switch {
	case required != "":
		t.stop("objects.%s sets %s to %v, but %s", key, path, val, required)
		return
	case !ok:
		t.stop("objects.%s: set %s, but the translation removes or replaces what holds it", key, path)
		return
	// checking if nothing below wrote the field and the source has it set to the value already, if so theres nothing to do
	case !written && len(ops) == before && depth == len(segs)-1 && sameValue(o.Object, segs, val):
		return
	}
	// checking if an op above the path holds the value now, if not its added from the deepest part of the path the source has
	if !written {
		ops = append(ops, Op{Op: "add", Path: pointer(segs[:depth+1]), Value: nest(segs[depth+1:], val)})
	}
	p.Ops = ops
	p.Why = append(p.Why, fmt.Sprintf("%s set to %v, as the target profile's objects says", path, val))
}

// sameValue tells if an object has a value at a path's keys, compared as JSON would, so 1 and "1" differ but int and float64 of one number don't
func sameValue(obj map[string]any, segs []string, val any) bool {
	got, found, _ := unstructured.NestedFieldNoCopy(obj, segs...)
	return found && reflect.DeepEqual(jsonValue(got), jsonValue(val))
}

// jsonValue gives back a value as JSON decodes it
func jsonValue(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	// the error is dropped: it was marshalled just above
	_ = json.Unmarshal(b, &out)
	return out
}

// moveClass leaves a source StorageClass out for a class the target already has, records where its claims move, and says what that class may not carry
func (t *translator) moveClass(p *Patch, ref, cls, why string, src *capability.StorageTier, params map[string]string, iops, thr int) {
	p.Delete = true
	t.classTo[p.Name] = cls
	p.Why = append(p.Why, why)
	// checking if the source set its own performance, if so its said the target's class decides it now
	if iops > 0 || thr > 0 {
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("%s's performance (%s) isn't carried: its claims move to the target profile's class %s, which sets the performance on %s", ref, perfWords(iops, thr), cls, t.tgt.Name))
	}
	// checking if the source keeps its disks in several zones, if so the user chooses, the profile's class may keep them in one, profileZones is below
	if v, ok := zoneValue(src, params); ok {
		t.profileZones(p, ref, cls, v, []any{p.Name, params, cls})
	}
}

// profileZones takes a class whose source kept its disks in several zones, or may have, its ref, the target profile's class its claims move to, the zone redundancy and the decision's basis, and has the user choose
// SetDrift can't see into the profile's class, so it may keep each disk in one zone: target-defaults takes that and says what may be lost, the other modes ask, single-zone is said on the patch
func (t *translator) profileZones(p *Patch, ref, cls, v string, basis any) {
	t.zonesInto(p, ref, cls, v, basis, false)
}

// zonesInto is profileZones, for the target profile's class the claims move to, or with kept for the target's own class by the name, which the profile's map keeps
func (t *translator) zonesInto(p *Patch, ref, cls, v string, basis any, kept bool) {
	claims, class := "its claims move to the target profile's class "+cls, "the profile's class "+cls
	if kept {
		claims, class = "its claims keep the target's own class "+cls+", which the target profile's map keeps", "the target's class "+cls
	}
	// checking if the mode takes the target's defaults, if so its not asked, the loss is listed
	if t.mode == ModeTargetDefaults {
		p.Why = append(p.Why, fmt.Sprintf("%s, as --mode target-defaults asks, which may keep each disk in one zone: the source kept them in several (%s)", claims, v))
		t.r.Lost = append(t.r.Lost, Lost{What: shellmd.TextCell(ref) + "'s zone redundancy", Why: fmt.Sprintf("%s disks are kept in several zones, and %s may keep each disk in one zone", shellmd.TextCell(v), shellmd.TextCell(class)), ToDo: "Check the class, or replicate the data across zones"})
		return
	}
	what := fmt.Sprintf("%s keeps its disks in several zones (%s), and %s, which SetDrift can't see into: if %s keeps each disk in one zone, a zone outage takes its volumes down", ref, v, claims, cls)
	switch t.decide(Decision{Feature: "zone-redundancy/" + qualifiedName(p), What: what, Options: []string{MultiAZ, SingleZone}, Basis: Fingerprint(basis)}) {
	case MultiAZ:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("ZONE REDUNDANCY BY HAND: %s keeps its disks in several zones (%s), and %s. Check %s keeps disks in several zones, or replicate the data yourself", ref, v, claims, cls))
		t.r.Lost = append(t.r.Lost, Lost{What: shellmd.TextCell(ref) + "'s zone redundancy", Why: fmt.Sprintf("%s disks are kept in several zones, and %s may not be", shellmd.TextCell(v), shellmd.TextCell(class)), ToDo: "Check the class, or replicate the data across zones"})
	case SingleZone:
		p.Why = append(p.Why, fmt.Sprintf("its claims' disks may be kept in one zone by %s, as decided: the source kept them in several (%s)", cls, v))
	}
}

// conflictZones takes a class whose parameters conflict, like skuName and skuname set to different SKUs, so whether it kept its disks in several zones can't be read, and the target profile's class its claims move to, and has the user choose
// target-defaults takes the profile's class and says what may be lost, the other modes ask
func (t *translator) conflictZones(p *Patch, ref, cls string, params map[string]string) {
	set := formatParams(params)
	lost := Lost{What: shellmd.TextCell(ref) + "'s zone redundancy", Why: fmt.Sprintf("its parameters conflict (%s), so whether it kept disks in several zones isn't known, and the profile's class %s may keep each disk in one zone", shellmd.TextCell(set), shellmd.TextCell(cls)), ToDo: "Check the class, or replicate the data across zones"}
	if t.mode == ModeTargetDefaults {
		p.Why = append(p.Why, fmt.Sprintf("its claims move to the target profile's class %s, as --mode target-defaults asks, which may keep each disk in one zone: the source's parameters conflict (%s), so whether it kept them in several isn't known", cls, set))
		t.r.Lost = append(t.r.Lost, lost)
		return
	}
	what := fmt.Sprintf("%s sets parameters that conflict (%s), so whether it kept its disks in several zones isn't known, and its claims move to the target profile's class %s, which SetDrift can't see into: if the source kept them in several and %s keeps each disk in one zone, a zone outage takes its volumes down", ref, set, cls, cls)
	switch t.decide(Decision{Feature: "zone-redundancy/" + qualifiedName(p), What: what, Options: []string{MultiAZ, SingleZone}, Basis: Fingerprint([]any{p.Name, params, cls})}) {
	case MultiAZ:
		t.r.Notes = append(t.r.Notes, fmt.Sprintf("ZONE REDUNDANCY BY HAND: %s may keep its disks in several zones, its parameters conflict (%s), and its claims move to the target profile's class %s. Check %s keeps disks in several zones, or replicate the data yourself", ref, set, cls, cls))
		t.r.Lost = append(t.r.Lost, lost)
	case SingleZone:
		p.Why = append(p.Why, fmt.Sprintf("its claims' disks may be kept in one zone by %s, as decided: the source's parameters conflict (%s)", cls, set))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
