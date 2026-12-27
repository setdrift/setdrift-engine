// the checks snapshot scan makes on a protobuf snapshot before it trusts what it parsed, as a parse can hide a value
// a field given twice keeps only the last, and a field this version doesnt know is kept but never written as JSON, so neither value would be scanned

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// errWire is protobuf that doesnt parse, the caller says so without its content
var errWire = errors.New("protobuf that doesn't parse")

// hide is why the parse would hide a value, a field given twice, or one this version doesnt know or given with a wire type its kind doesnt have
type hide int

const (
	hideNone hide = iota
	hideTwice
	hideUnknown
)

// twiceField takes the protobuf bytes of a snapshot and gives back where the parse would hide a value, "resource N" or "the snapshot", and why, hideNone when it wouldnt
// a field that isnt repeated or a map keeps its last value, a message one is merged, and a map keeps the last value of a key, so each hides the first
// two fields of one oneof hide the first the same way
// a field this version doesnt know, or given with a wire type its kind doesnt have, is kept as unknown or, in a map's entry, dropped, so neither is scanned
func twiceField(b []byte) (string, hide, error) {
	var where string
	why := hideNone
	resources, cur := 0, protowire.Number(0)
	md := (&snapshotv1alpha1.Snapshot{}).ProtoReflect().Descriptor()
	// invoking twiceIn on the snapshot, its defined below, at the top each resource is counted so a field in one is told by its number
	err := twiceIn(b, md, func(num protowire.Number) {
		cur = num
		if cur == 6 {
			resources++
		}
	}, func(h hide) {
		why = h
		where = "the snapshot"
		// checking if its in a resource, its fields are walked as the resource field
		if cur == 6 {
			where = "resource " + strconv.Itoa(resources)
		}
	})
	return where, why, err
}

// twiceIn walks one message's bytes by its descriptor, calling field at each top level field it finds and stop when the parse would hide a value, then stopping
// field is nil below the top, as the resource a nested field is in is the top level field it came in
func twiceIn(b []byte, md protoreflect.MessageDescriptor, field func(protowire.Number), stop func(hide)) error {
	seen := map[protowire.Number]bool{}
	oneofs := map[protoreflect.FullName]bool{}
	mapKeys := map[protowire.Number]map[string]bool{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return errWire
		}
		b = b[n:]
		// invoking protowire.ConsumeFieldValue to find the end of the value, a group included
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return errWire
		}
		val := b[:m]
		b = b[m:]
		if field != nil {
			field(num)
		}
		fd := md.Fields().ByNumber(num)
		// checking if its a field this version doesnt know, or given with a wire type its kind doesnt have, a map's entry knows only its key and value
		if fd == nil || !wireFits(fd, typ) {
			stop(hideUnknown)
			return nil
		}
		// checking if its a field that keeps one value, if so its given twice when its been seen, or another of its oneof has
		if fd.Cardinality() != protoreflect.Repeated && !fd.IsMap() {
			o := fd.ContainingOneof()
			if seen[num] || (o != nil && !o.IsSynthetic() && oneofs[o.FullName()]) {
				stop(hideTwice)
				return nil
			}
			seen[num] = true
			if o != nil {
				oneofs[o.FullName()] = true
			}
		}
		// checking if its a message, if so its fields are walked too, a map's entry is one
		if fd.Kind() == protoreflect.MessageKind {
			v, _ := protowire.ConsumeBytes(val)
			stopped := hideNone
			if err := twiceIn(v, fd.Message(), nil, func(h hide) { stopped = h }); err != nil {
				return err
			}
			// checking if its a map, if so a key it already has hides the first value
			if stopped == hideNone && fd.IsMap() {
				key, err := mapKey(v, fd.MapKey())
				if err != nil {
					return err
				}
				if mapKeys[num] == nil {
					mapKeys[num] = map[string]bool{}
				}
				if mapKeys[num][key] {
					stopped = hideTwice
				}
				mapKeys[num][key] = true
			}
			if stopped != hideNone {
				stop(stopped)
				return nil
			}
		}
	}
	return nil
}

// wireFits takes a field and the wire type it was given with and gives back true when its kind is written with that type
// a repeated number can also be packed, given as bytes, and a group is never one, as the snapshot has none
func wireFits(fd protoreflect.FieldDescriptor, typ protowire.Type) bool {
	var want protowire.Type
	switch fd.Kind() {
	case protoreflect.BoolKind, protoreflect.EnumKind, protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Uint32Kind,
		protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Uint64Kind:
		want = protowire.VarintType
	case protoreflect.Fixed32Kind, protoreflect.Sfixed32Kind, protoreflect.FloatKind:
		want = protowire.Fixed32Type
	case protoreflect.Fixed64Kind, protoreflect.Sfixed64Kind, protoreflect.DoubleKind:
		want = protowire.Fixed64Type
	case protoreflect.StringKind, protoreflect.BytesKind, protoreflect.MessageKind:
		return typ == protowire.BytesType
	default:
		return false
	}
	return typ == want || (fd.IsList() && typ == protowire.BytesType)
}

// mapKey takes a map entry's bytes and its key's descriptor and gives back the key, a missing one is its zero value
func mapKey(b []byte, kd protoreflect.FieldDescriptor) (string, error) {
	key := ""
	if kd.Kind() != protoreflect.StringKind && kd.Kind() != protoreflect.BytesKind {
		key = "0"
	}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return "", errWire
		}
		b = b[n:]
		m := protowire.ConsumeFieldValue(num, typ, b)
		if m < 0 {
			return "", errWire
		}
		// checking if its the key, a later one replaces it, as the parse does
		if num == 1 {
			switch typ {
			case protowire.BytesType:
				v, _ := protowire.ConsumeBytes(b[:m])
				key = string(v)
			case protowire.VarintType:
				v, _ := protowire.ConsumeVarint(b[:m])
				key = strconv.FormatUint(v, 10)
			default:
				key = fmt.Sprintf("%d:%x", typ, b[:m])
			}
		}
		b = b[m:]
	}
	return key, nil
}

// oneFrame takes zstd bytes and gives back true when theyre one zstd frame and nothing after it, a skippable frame included, by walking its header and blocks
// the decoder reads every frame and skips a skippable one, so a value in either is never scanned
func oneFrame(b []byte) bool {
	if len(b) < 5 || binary.LittleEndian.Uint32(b) != 0xFD2FB528 {
		return false
	}
	fhd := b[4]
	// checking the reserved bit, a frame with it set doesnt decode
	if fhd&0x08 != 0 {
		return false
	}
	single := fhd&0x20 != 0
	n := 5
	if !single {
		n++
	}
	n += []int{0, 1, 2, 4}[fhd&0x03]
	fcs := []int{0, 2, 4, 8}[fhd>>6]
	if fcs == 0 && single {
		fcs = 1
	}
	n += fcs
	// going through each block, its 3 byte header has the last block bit, the type and the size
	for {
		if len(b) < n+3 {
			return false
		}
		h := uint32(b[n]) | uint32(b[n+1])<<8 | uint32(b[n+2])<<16
		n += 3
		size := int(h >> 3)
		switch (h >> 1) & 0x03 {
		case 1:
			// an RLE block is one byte repeated size times
			size = 1
		case 3:
			return false
		}
		n += size
		if h&1 != 0 {
			break
		}
	}
	// checking for the checksum, then that the frame ends the bytes
	if fhd&0x04 != 0 {
		n += 4
	}
	return n == len(b)
}

// unknownField takes a parsed snapshot and gives back where a field this version doesnt know is, "resource N" or "the snapshot", empty when none is
func unknownField(s *snapshotv1alpha1.Snapshot) string {
	// checking each resource first, so the one its in is told
	for i, r := range s.GetResources() {
		if hasUnknown(r.ProtoReflect()) {
			return "resource " + strconv.Itoa(i+1)
		}
	}
	if hasUnknown(s.ProtoReflect()) {
		return "the snapshot"
	}
	return ""
}

// hasUnknown takes a message and gives back true when it or any message in it has a field its descriptor doesnt know
func hasUnknown(m protoreflect.Message) bool {
	if len(m.GetUnknown()) > 0 {
		return true
	}
	found := false
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		// checking if its a map with message values, a list of messages, or a message
		case fd.IsMap():
			if fd.MapValue().Message() != nil {
				v.Map().Range(func(_ protoreflect.MapKey, mv protoreflect.Value) bool {
					found = hasUnknown(mv.Message())
					return !found
				})
			}
		case fd.IsList():
			if fd.Message() != nil {
				l := v.List()
				for i := 0; i < l.Len() && !found; i++ {
					found = hasUnknown(l.Get(i).Message())
				}
			}
		case fd.Message() != nil:
			found = hasUnknown(v.Message())
		}
		return !found
	})
	return found
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
