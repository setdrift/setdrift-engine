package translate

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/platform"
)

// sourceRecord is what SourceClassAnnotation holds, a class as it was before its first translation: its platform, the field translate rewrites and its parameters
// the field is the class's own, a StorageClass's provisioner, a VolumeSnapshotClass's driver, a SecretProviderClass's provider, so a StorageClass's record reads as it always has
type sourceRecord struct {
	Platform   string
	Value      string
	Parameters map[string]string
}

// sourceOf reads the original an earlier translation recorded on a class, field naming what it rewrites, ok false when theres none or it doesnt parse
func sourceOf(ann map[string]any, field string) (sourceRecord, bool) {
	v, _ := ann[capability.SourceClassAnnotation].(string)
	var raw map[string]any
	if v == "" || json.Unmarshal([]byte(v), &raw) != nil {
		return sourceRecord{}, false
	}
	rec := sourceRecord{Parameters: map[string]string{}}
	rec.Platform, _ = raw["platform"].(string)
	rec.Value, _ = raw[field].(string)
	if rec.Value == "" || rec.Platform == "" {
		return sourceRecord{}, false
	}
	if pm, ok := raw["parameters"].(map[string]any); ok {
		for k, v := range pm {
			rec.Parameters[k] = fmt.Sprint(v)
		}
	}
	return rec, true
}

// source works out where a class's translation starts, the first step of every class a translation rewrites
// going back to the platform an earlier translation recorded, home is true with the original, for restore to write exactly
// going on to another platform, the original is given back, the truest source, not the translation of it
// a first translation records the class as it is, so translating back restores it
func (t *translator) source(p *Patch, ann map[string]any, field, value string, params map[string]string) (rec sourceRecord, home bool) {
	if orig, ok := sourceOf(ann, field); ok {
		return orig, platform.Distribution(orig.Platform) == t.to
	}
	// written in the order platform, field, parameters, as a StorageClass's record always was
	// the errors are dropped: marshalling strings and a string map can't fail
	pl, _ := json.Marshal(string(t.from))
	fl, _ := json.Marshal(field)
	vl, _ := json.Marshal(value)
	b := `{"platform":` + string(pl) + `,` + string(fl) + `:` + string(vl)
	if len(params) > 0 {
		pm, _ := json.Marshal(params)
		b += `,"parameters":` + string(pm)
	}
	b += `}`
	if ann == nil {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations", Value: map[string]any{capability.SourceClassAnnotation: b}})
	} else {
		p.Ops = append(p.Ops, Op{Op: "add", Path: "/metadata/annotations/" + escape(capability.SourceClassAnnotation), Value: b})
	}
	return sourceRecord{Platform: string(t.from), Value: value, Parameters: params}, false
}

// restore writes the original a translation recorded back exactly, at fieldPath and paramsPath, and removes the record
// hadParams says the object has parameters now, which go when the original had none
func (t *translator) restore(p *Patch, rec sourceRecord, fieldPath, paramsPath string, hadParams bool) {
	p.Ops = append(p.Ops, Op{Op: "replace", Path: fieldPath, Value: rec.Value})
	switch {
	case len(rec.Parameters) > 0:
		p.Ops = append(p.Ops, Op{Op: "add", Path: paramsPath, Value: anyMap(rec.Parameters)})
	case hadParams:
		p.Ops = append(p.Ops, Op{Op: "remove", Path: paramsPath})
	}
	p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(capability.SourceClassAnnotation)})
	field := fieldPath[strings.LastIndex(fieldPath, "/")+1:]
	what := field + " " + rec.Value
	if len(rec.Parameters) > 0 {
		what += " with " + formatParams(rec.Parameters)
	}
	p.Why = append(p.Why, fmt.Sprintf("the original %s class an earlier translation recorded is restored exactly, %s", t.tgt.Name, what))
}

// platformName gives back a recorded platform's name, the distribution itself when the map doesnt know it
func (t *translator) platformName(d string) string {
	if p := t.m.For(platform.Distribution(d)); p != nil {
		return p.Name
	}
	return d
}

// anyMap gives back a string map as a map of any, the shape a patch value takes
func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range maps.All(m) {
		out[k] = v
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
