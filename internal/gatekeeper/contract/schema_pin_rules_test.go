// tests the rules TestSchemaPin applies, on small made-up schemas, so each failure it can give is seen to fire

package contract

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

const pinDigest = "sha256:8dee4cffed82ae7e51441646a07e54c3d13af59e241fb6b9e02835ba01f96f16"

// addonSchema builds a one-message file whose Addon.version has the given type
func addonSchema(t *testing.T, version descriptorpb.FieldDescriptorProto_Type) protoreflect.MessageDescriptor {
	t.Helper()
	opt := descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum()
	rep := descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
	str := descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum()
	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("acme/shop.proto"),
		Package: proto.String("acme.shop"),
		Syntax:  proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{{
			Name: proto.String("Addon"),
			Field: []*descriptorpb.FieldDescriptorProto{
				{Name: proto.String("name"), Number: proto.Int32(1), Label: opt, Type: str, JsonName: proto.String("name")},
				{Name: proto.String("version"), Number: proto.Int32(2), Label: opt, Type: version.Enum(), JsonName: proto.String("version")},
				{Name: proto.String("names"), Number: proto.Int32(3), Label: rep, Type: str, JsonName: proto.String("names")},
				{Name: proto.String("labels"), Number: proto.Int32(4), Label: rep, Type: descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(), TypeName: proto.String(".acme.shop.Addon.LabelsEntry"), JsonName: proto.String("labels")},
			},
			NestedType: []*descriptorpb.DescriptorProto{{
				Name: proto.String("LabelsEntry"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{Name: proto.String("key"), Number: proto.Int32(1), Label: opt, Type: str, JsonName: proto.String("key")},
					{Name: proto.String("value"), Number: proto.Int32(2), Label: opt, Type: str, JsonName: proto.String("value")},
				},
				Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
			}},
		}},
	}
	fd, err := protodesc.NewFile(fdp, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fd.Messages().ByName("Addon")
}

func TestSchemaFieldLines(t *testing.T) {
	got := strings.Join(schemaFields(addonSchema(t, descriptorpb.FieldDescriptorProto_TYPE_STRING)), "\n")
	want := strings.Join([]string{
		"acme.shop.Addon 1 name string",
		"acme.shop.Addon 2 version string",
		"acme.shop.Addon 3 names repeated string",
		"acme.shop.Addon 4 labels map string string",
	}, "\n")
	if got != want {
		t.Errorf("schemaFields\n%s\nwant\n%s", got, want)
	}
}

func TestSchemaPinRules(t *testing.T) {
	old := schemaFields(addonSchema(t, descriptorpb.FieldDescriptorProto_TYPE_STRING))
	rec := schemaRecord{digest: pinDigest, fields: set(old...)}

	cases := []struct {
		name   string
		head   []string
		gap    map[string]bool
		frozen []string
		digest string
		want   []string
	}{
		{name: "same schema passes", head: old, digest: pinDigest},
		{
			name:   "a type change fails",
			head:   schemaFields(addonSchema(t, descriptorpb.FieldDescriptorProto_TYPE_INT64)),
			digest: pinDigest,
			want:   []string{"acme.shop.Addon 2 version int64"},
		},
		{
			name:   "a digest the record wasn't written for fails",
			head:   old,
			digest: "sha256:" + strings.Repeat("0", 64),
			want:   []string{"release a new gatekeeper", "make gatekeeper-schema"},
		},
		{
			name:   "an empty digest fails on its own",
			head:   old,
			digest: "",
			want:   []string{"no gatekeeper.image.digest", "a digest is required, because the chart runs the image by digest"},
		},
		{
			name:   "an entry outside the frozen gap fails",
			head:   append([]string{"acme.shop.Addon 5 owner string"}, old...),
			gap:    set("acme.shop.Addon 5 owner string"),
			digest: pinDigest,
			want:   []string{"aren't in frozenGap", "acme.shop.Addon 5 owner string"},
		},
		{
			name:   "a frozen gap entry passes",
			head:   append([]string{"acme.shop.Addon 5 owner string"}, old...),
			gap:    set("acme.shop.Addon 5 owner string"),
			frozen: []string{"acme.shop.Addon 5 owner string"},
			digest: pinDigest,
		},
		{
			name:   "a gap entry the record has is stale",
			head:   old,
			gap:    set("acme.shop.Addon 1 name string"),
			frozen: []string{"acme.shop.Addon 1 name string"},
			digest: pinDigest,
			want:   []string{"already in the record", "acme.shop.Addon 1 name string"},
		},
		{
			name:   "a gap entry the proto doesn't have is stale",
			head:   old,
			gap:    set("acme.shop.Addon 9 gone string"),
			frozen: []string{"acme.shop.Addon 9 gone string"},
			digest: pinDigest,
			want:   []string{"no longer has", "acme.shop.Addon 9 gone string"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			problems := strings.Join(checkPin("gatekeeper-v0.1.1", c.digest, c.head, rec, c.gap, set(c.frozen...)), "\n")
			if len(c.want) == 0 && problems != "" {
				t.Fatalf("want no problems, got\n%s", problems)
			}
			for _, w := range c.want {
				if !strings.Contains(problems, w) {
					t.Errorf("want %q in\n%s", w, problems)
				}
			}
		})
	}
}

// writeTestRecord writes a .fields file for tag with the given digest, the way writeRecord lays it out
func writeTestRecord(t *testing.T, dir, tag, digest string, fields []string) {
	t.Helper()
	body := tagHeader + tag + " accepts, from " + snapshotPB + " at that tag\n" + digestHeader + digest + "\n" + strings.Join(fields, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(dir, tag+".fields"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// a tag bumped in the chart without its digest still runs the old image, so a record for the new tag with the old digest fails
func TestSchemaPinTagOnlyBump(t *testing.T) {
	head := schemaFields(addonSchema(t, descriptorpb.FieldDescriptorProto_TYPE_STRING))
	dir := t.TempDir()
	writeTestRecord(t, dir, "gatekeeper-v0.1.1", pinDigest, head)

	problems, err := pinProblems(dir, "gatekeeper-v0.1.1", pinDigest, head, nil)
	if err != nil || len(problems) > 0 {
		t.Fatalf("one record: want no problems, got %v, %v", problems, err)
	}
	if err := digestReused(dir, "gatekeeper-v0.2.0", pinDigest); err == nil {
		t.Error("writing gatekeeper-v0.2.0 with the gatekeeper-v0.1.1 digest: want a refusal")
	}

	writeTestRecord(t, dir, "gatekeeper-v0.2.0", pinDigest, head)
	problems, err = pinProblems(dir, "gatekeeper-v0.2.0", pinDigest, head, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(problems, "\n")
	for _, w := range []string{"gatekeeper-v0.1.1 record has that digest", "the tag changed but the digest didn't", "bump gatekeeper.image tag and digest together"} {
		if !strings.Contains(got, w) {
			t.Errorf("want %q in\n%s", w, got)
		}
	}
}

// a different image under the same tag needs a new gatekeeper tag, so update refuses to re-record its digest
func TestSchemaPinDigestChange(t *testing.T) {
	head := schemaFields(addonSchema(t, descriptorpb.FieldDescriptorProto_TYPE_STRING))
	dir := t.TempDir()
	record := filepath.Join(dir, "gatekeeper-v0.1.1.fields")

	if err := digestChanged(filepath.Join(dir, "gatekeeper-v0.2.0.fields"), "gatekeeper-v0.2.0", pinDigest); err != nil {
		t.Errorf("no record yet: want no refusal, got %v", err)
	}
	writeTestRecord(t, dir, "gatekeeper-v0.1.1", pinDigest, head)
	if err := digestChanged(record, "gatekeeper-v0.1.1", pinDigest); err != nil {
		t.Errorf("same digest: want no refusal, got %v", err)
	}
	err := digestChanged(record, "gatekeeper-v0.1.1", "sha256:"+strings.Repeat("0", 64))
	if err == nil {
		t.Fatal("a new digest on the same tag: want a refusal")
	}
	for _, w := range []string{"needs a new gatekeeper tag", "delete " + record + " first"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("want %q in\n%v", w, err)
		}
	}

	writeTestRecord(t, dir, "gatekeeper-v0.1.1", "", head)
	if err := digestChanged(record, "gatekeeper-v0.1.1", pinDigest); err != nil {
		t.Errorf("a record with no digest: want no refusal, got %v", err)
	}
}

func TestReadRecordTag(t *testing.T) {
	dir := t.TempDir()
	writeTestRecord(t, dir, "gatekeeper-v0.1.1", pinDigest, []string{"acme.shop.Addon 1 name string"})
	rec, err := readRecord(filepath.Join(dir, "gatekeeper-v0.1.1.fields"))
	if err != nil || rec.tag != "gatekeeper-v0.1.1" || rec.digest != pinDigest {
		t.Fatalf("got %+v, %v", rec, err)
	}
	if err := os.Rename(filepath.Join(dir, "gatekeeper-v0.1.1.fields"), filepath.Join(dir, "gatekeeper-v0.2.0.fields")); err != nil {
		t.Fatal(err)
	}
	if _, err := readRecord(filepath.Join(dir, "gatekeeper-v0.2.0.fields")); err == nil || !strings.Contains(err.Error(), "file name says") {
		t.Errorf("want a tag mismatch error, got %v", err)
	}
}

func TestGatekeeperTag(t *testing.T) {
	for _, tag := range []string{"v0.1.1", "v10.0.22"} {
		if _, err := gatekeeperTag(tag); err != nil {
			t.Errorf("%s: %v", tag, err)
		}
	}
	for _, tag := range []string{"", "v0.1", "0.1.1", "v0.1.1-rc1", "v0.1.1 ", "latest"} {
		if _, err := gatekeeperTag(tag); err == nil || !strings.Contains(err.Error(), "like v0.1.1") {
			t.Errorf("%q: want a version error, got %v", tag, err)
		}
	}
}

func TestRawDescForm(t *testing.T) {
	src := "package acme\n\nvar file_acme_shop_proto_rawDesc = []byte{0x0a}\n"
	if _, err := rawDesc([]byte(src)); err == nil || !strings.Contains(err.Error(), "string constant") {
		t.Errorf("want a form error, got %v", err)
	}
	src = "package acme\n\nvar file_acme_shop_proto_rawDesc []byte\n"
	if _, err := rawDesc([]byte(src)); err == nil {
		t.Error("want an error for a _rawDesc with no value")
	}
	src = "package acme\n\nconst file_acme_shop_proto_rawDesc = \"\" +\n\t\"\\n\\x0e\" +\n\t\"acme\"\n"
	if got, err := rawDesc([]byte(src)); err != nil || got != "\n\x0eacme" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestTagImports(t *testing.T) {
	fdp := &descriptorpb.FileDescriptorProto{
		Name:       proto.String("acme/shop.proto"),
		Package:    proto.String("acme.shop"),
		Syntax:     proto.String("proto3"),
		Dependency: []string{"google/protobuf/timestamp.proto", "acme/orders.proto"},
	}
	if _, err := tagFile(fdp); err == nil || !strings.Contains(err.Error(), "acme/orders.proto") {
		t.Errorf("want an error naming the import, got %v", err)
	}
	fdp.Dependency = fdp.Dependency[:1]
	if _, err := tagFile(fdp); err != nil {
		t.Errorf("timestamp alone: %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
