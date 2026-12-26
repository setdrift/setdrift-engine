// reads the record an earlier version of SetDrift kept on a translated class, the platform and settings it had before, retired for target profiles

package translate

import (
	"encoding/json"
	"fmt"
	"maps"

	"setdrift.io/setdrift-engine/pkg/capability"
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

// dropRecord takes a class's patch and annotations, and removes the record an earlier version of SetDrift kept on a translated class
// the record is retired: a translation goes from the class as it is, and a target profile says what it becomes, setdrift target-profile reads an old record once
func (t *translator) dropRecord(p *Patch, ann map[string]any) {
	// checking if the class carries a record, if not theres nothing to remove
	if _, ok := ann[capability.SourceClassAnnotation]; !ok {
		return
	}
	p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(capability.SourceClassAnnotation)})
	p.Why = append(p.Why, "the record "+capability.SourceClassAnnotation+" an earlier version kept is removed: a target profile says what the class is on the target now, and setdrift target-profile reads the record from this export")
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
