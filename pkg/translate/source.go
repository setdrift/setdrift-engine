// removes the record an earlier version of SetDrift kept on a translated class, the platform and settings it had before, which nothing reads any more

package translate

import (
	"setdrift.io/setdrift-engine/pkg/capability"
)

// dropRecord takes a class's patch and annotations, and removes the record an earlier version of SetDrift kept on a translated class
// the record is retired: a translation goes from the class as it is, and a target profile says what it becomes, nothing reads an old record
func (t *translator) dropRecord(p *Patch, ann map[string]any) {
	// checking if the class carries a record, if not theres nothing to remove
	if _, ok := ann[capability.SourceClassAnnotation]; !ok {
		return
	}
	p.Ops = append(p.Ops, Op{Op: "remove", Path: "/metadata/annotations/" + escape(capability.SourceClassAnnotation)})
	p.Why = append(p.Why, "the record "+capability.SourceClassAnnotation+" an earlier version kept is removed, unread: each translation goes from the class as it is, and a target profile says what the class is on the target")
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
