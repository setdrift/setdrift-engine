// records on a class the platform and settings it had before its first translation, so translating it back restores them exactly

package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// sourceRecord is what SourceClassAnnotation holds, a class as it was before its first translation, its platform, the field translate rewrites and its parameters
// the field is the class's own, a StorageClass's provisioner, a VolumeSnapshotClass's driver, a SecretProviderClass's provider, so a StorageClass's record reads as it always has
type sourceRecord struct {
	// the platform the class was on before its first translation
	Platform string
	// the value of the field translate rewrites, like a StorageClass's provisioner
	Value string
	// the class's parameters before its first translation
	Parameters map[string]string
}

// sourceOf takes a class's annotations and the name of the field translate rewrites, and reads the original an earlier translation recorded
// ok is false when theres no record or it doesnt parse
func sourceOf(ann map[string]any, field string) (sourceRecord, bool) {
	v, _ := ann[capability.SourceClassAnnotation].(string)
	var raw map[string]any
	// checking if theres no record or it isnt JSON, if so theres no original
	if v == "" || json.Unmarshal([]byte(v), &raw) != nil {
		return sourceRecord{}, false
	}
	rec := sourceRecord{Parameters: map[string]string{}}
	rec.Platform, _ = raw["platform"].(string)
	rec.Value, _ = raw[field].(string)
	// checking if the record lacks the field or the platform, if so it isnt used
	if rec.Value == "" || rec.Platform == "" {
		return sourceRecord{}, false
	}
	// checking if the record has parameters, if so theyre read as strings
	if pm, ok := raw["parameters"].(map[string]any); ok {
		// copying each parameter
		for k, v := range pm {
			rec.Parameters[k] = fmt.Sprint(v)
		}
	}
	return rec, true
}

// source takes a patch, the class's annotations, the field translate rewrites with its value, and its parameters, and works out where the class's translation starts
// its the first step of every class a translation rewrites
// going back to the platform an earlier translation recorded, home is true with the original, for restore to write exactly
// going on to another platform, the original is given back, the truest source, not the translation of it
// a first translation records the class as it is, so translating back restores it
func (t *translator) source(p *Patch, ann map[string]any, field, value string, params map[string]string) (rec sourceRecord, home bool) {
	// invoking sourceOf and checking if an earlier translation recorded the original, if so its given back, home when the target is its platform, its defined above
	if orig, ok := sourceOf(ann, field); ok {
		return orig, platform.Distribution(orig.Platform) == t.to
	}
	// written in the order platform, field, parameters, as a StorageClass's record always was
	// the errors are dropped, marshalling strings and a string map cant fail
	pl, _ := json.Marshal(string(t.from))
	fl, _ := json.Marshal(field)
	vl, _ := json.Marshal(value)
	b := `{"platform":` + string(pl) + `,` + string(fl) + `:` + string(vl)
	// checking if the class has parameters, if so theyre recorded too
	if len(params) > 0 {
		pm, _ := json.Marshal(params)
		b += `,"parameters":` + string(pm)
	}
	b += `}`
	// checking if the class has no annotations, if so the record is added with the annotations map, otherwise as one annotation
	if ann == nil {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{capability.SourceClassAnnotation: b}})
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(capability.SourceClassAnnotation), Value: b})
	}
	return sourceRecord{Platform: string(t.from), Value: value, Parameters: params}, false
}

// restore takes a patch, the original a translation recorded, the paths of the field and the parameters, and writes the original back exactly, then removes the record
// hadParams says the object has parameters now, which go when the original had none
func (t *translator) restore(p *Patch, rec sourceRecord, fieldPath, paramsPath string, hadParams bool) {
	p.Ops = append(p.Ops, Op{Op: "replace", Path: fieldPath, Value: rec.Value})
	// checking what to do with the parameters, the original's are written back, or the ones the class has now go when the original had none
	switch {
	case len(rec.Parameters) > 0:
		p.Ops = append(p.Ops, Op{Op: "add", Path: paramsPath, Value: anyMap(rec.Parameters)})
	case hadParams:
		p.Ops = append(p.Ops, Op{Op: "remove", Path: paramsPath})
	}
	// removing the record, the class is home again
	p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(capability.SourceClassAnnotation)})
	// the field's name is the last part of its path, for the reason
	field := fieldPath[strings.LastIndex(fieldPath, "/")+1:]
	what := field + " " + rec.Value
	// checking if the original had parameters, if so the reason lists them
	if len(rec.Parameters) > 0 {
		what += " with " + formatParams(rec.Parameters)
	}
	p.Why = append(p.Why, fmt.Sprintf("the original %s class an earlier translation recorded is restored exactly, %s", t.tgt.Name, what))
}

// platformName takes a recorded platform and gives back its name, the distribution itself when the map doesnt know it
func (t *translator) platformName(d string) string {
	// invoking For and checking if the map knows the platform, its defined in pkg/capability/capability.go
	if p := t.m.For(platform.Distribution(d)); p != nil {
		return p.Name
	}
	return d
}

// anyMap takes a string map and gives it back as a map of any, the shape a patch value takes
func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	// copying each entry
	for k, v := range maps.All(m) {
		out[k] = v
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
