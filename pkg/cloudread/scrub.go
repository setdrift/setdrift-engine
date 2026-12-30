// drops any value a cloud read brought in that is too long or looks like a credential, before the snapshot is signed
// the inventory packages keep metadata only, this is the second guard for a value someone typed into a field, like an IAM condition

package cloudread

import (
	"strconv"

	"google.golang.org/protobuf/reflect/protoreflect"

	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// MaxValue is the longest string a cloud read keeps, the gatekeeper's limit, a longer one is dropped and its path kept
const MaxValue = 8 << 10

// Scrub takes the snapshot after a cloud read, and blanks every string in the cloud inventories, the volumes' AWS details and the cloud read itself that is over MaxValue or holds a credential shape
// each blanked value's path, never the value, goes in the cloud read's dropped
func Scrub(snap *snapshotv1alpha1.Snapshot) {
	inv := snap.GetInventory()
	cr := inv.GetCloudRead()
	if inv == nil || cr == nil {
		return
	}
	var dropped []string
	// drop records one value left out
	drop := func(path string) { dropped = append(dropped, path) }
	// going through each part a cloud read writes
	for _, part := range []struct {
		name string
		m    protoreflect.ProtoMessage
	}{{"inventory.aws", inv.Aws}, {"inventory.azure", inv.Azure}, {"inventory.gcp", inv.Gcp}} {
		// invoking scrub for each the read filled, its defined below
		if part.m.ProtoReflect().IsValid() {
			scrub(part.m.ProtoReflect(), part.name, drop)
		}
	}
	for i, v := range inv.GetVolumes() {
		if v.Aws != nil {
			scrub(v.Aws.ProtoReflect(), "inventory.volumes["+strconv.Itoa(i)+"].aws", drop)
		}
	}
	scrub(cr.ProtoReflect(), "inventory.cloud_read", drop)
	// going through the findings the cloud read added, their messages name grants and ARNs, never a value, this makes sure
	for i, f := range snap.GetFindings() {
		if (f.Code == CodeUnreadCloud || f.Code == CodeCloudExtraAccess) && (len(f.Message) > MaxValue || redact.HasCredential(f.Message)) {
			f.Message = "(a message that looked like it held a credential, left out)"
			drop("findings[" + strconv.Itoa(i) + "].message")
		}
	}
	cr.Dropped = append(cr.Dropped, dropped...)
}

// scrub walks a message's string fields, blanking each too long or holding a credential shape
func scrub(m protoreflect.Message, path string, drop func(string)) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		p := path + "." + string(fd.Name())
		// checking which kind of field it is
		switch {
		case fd.IsList() && fd.Kind() == protoreflect.StringKind:
			l := v.List()
			for i := range l.Len() {
				if bad(l.Get(i).String()) {
					l.Set(i, protoreflect.ValueOfString(""))
					drop(p + "[" + strconv.Itoa(i) + "]")
				}
			}
		case fd.IsList() && fd.Kind() == protoreflect.MessageKind:
			l := v.List()
			for i := range l.Len() {
				scrub(l.Get(i).Message(), p+"["+strconv.Itoa(i)+"]", drop)
			}
		case fd.IsMap():
			// no cloud message has a map, the value-free test keeps it so
		case fd.Kind() == protoreflect.StringKind:
			if bad(v.String()) {
				m.Clear(fd)
				drop(p)
			}
		case fd.Kind() == protoreflect.MessageKind:
			scrub(v.Message(), p, drop)
		}
		return true
	})
}

// bad tells if a value is too long to keep or holds a credential shape
func bad(s string) bool { return len(s) > MaxValue || redact.HasCredential(s) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
