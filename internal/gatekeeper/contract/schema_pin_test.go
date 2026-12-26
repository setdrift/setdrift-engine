// tests that the snapshot schema has no field the gatekeeper the chart pins doesnt know
// that gatekeeper refuses an unknown field with extra-field and locks down, so a new proto field needs a new gatekeeper release first
// enum values are left out: proto3 enums are open, an unknown value decodes as a number and passes the contract

package contract

import (
	"bufio"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/known/timestamppb"
	"sigs.k8s.io/yaml"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// make gatekeeper-schema sets it, writing the record from the pinned gatekeeper's tag
var updateSchema = flag.Bool("update-schema", false, "write the schema record from the pinned gatekeeper's git tag")

const (
	chartValues = "../../../charts/setdrift-agent/values.yaml"
	snapshotPB  = "pkg/snapshot/v1alpha1/snapshot.pb.go"
)

// TestSchemaPin fails when the snapshot proto has a field the pinned gatekeeper would refuse
func TestSchemaPin(t *testing.T) {
	tag, digest := pinnedGatekeeper(t)
	record := filepath.Join("testdata", "schema", tag+".fields")
	gap := filepath.Join("testdata", "schema", tag+".gap")
	if *updateSchema {
		writeRecord(t, tag, digest, record)
	}
	rec, err := readRecord(record)
	if err != nil {
		t.Fatalf("no schema record for the pinned %s (%v)\nrun make gatekeeper-schema to write it from the tag", tag, err)
	}
	allowed, err := readSet(gap)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	head := schemaFields(snapshotv1alpha1.File_setdrift_snapshot_v1alpha1_snapshot_proto.Messages().ByName("Snapshot"))
	for _, p := range checkPin(tag, digest, head, rec, allowed, set(frozenGap...)) {
		t.Error(p)
	}
}

// frozenGap is every entry the gap file may hold; growing the gap means editing this list, so it shows in review
// once the chart pins gatekeeper-v0.2.0 and the gap file is gone, empty this list
var frozenGap = []string{
	"setdrift.snapshot.v1alpha1.Finding 4 namespace string",
	"setdrift.snapshot.v1alpha1.Finding 5 count int32",
	"setdrift.snapshot.v1alpha1.Finding 6 kinds repeated string",
	"setdrift.snapshot.v1alpha1.Finding 7 names repeated string",
	"setdrift.snapshot.v1alpha1.KustomizeOrigin 1 path string",
	"setdrift.snapshot.v1alpha1.KustomizeOrigin 2 repo string",
	"setdrift.snapshot.v1alpha1.KustomizeOrigin 3 ref string",
	"setdrift.snapshot.v1alpha1.ListedType 1 group string",
	"setdrift.snapshot.v1alpha1.ListedType 2 kind string",
	"setdrift.snapshot.v1alpha1.Profile 10 workload_identity repeated string",
	"setdrift.snapshot.v1alpha1.Profile 11 node_pools repeated setdrift.snapshot.v1alpha1.ProfileNodePool",
	"setdrift.snapshot.v1alpha1.Profile 7 ingress_classes repeated setdrift.snapshot.v1alpha1.ProfileClass",
	"setdrift.snapshot.v1alpha1.Profile 8 gateway_classes repeated setdrift.snapshot.v1alpha1.ProfileClass",
	"setdrift.snapshot.v1alpha1.Profile 9 csi_drivers repeated string",
	"setdrift.snapshot.v1alpha1.ProfileClass 1 name string",
	"setdrift.snapshot.v1alpha1.ProfileClass 2 controller string",
	"setdrift.snapshot.v1alpha1.ProfileClass 3 default bool",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 1 name string",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 2 taints repeated string",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 3 pod_cidrs repeated string",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 4 spot optional bool",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 5 spot_varies bool",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 6 labels repeated string",
	"setdrift.snapshot.v1alpha1.ProfileNodePool 7 labels_read bool",
	"setdrift.snapshot.v1alpha1.Provenance 4 sources repeated setdrift.snapshot.v1alpha1.SourceCoordinates",
	"setdrift.snapshot.v1alpha1.Provenance 5 origin setdrift.snapshot.v1alpha1.KustomizeOrigin",
	"setdrift.snapshot.v1alpha1.ReadScope 6 listed repeated setdrift.snapshot.v1alpha1.ListedType",
	"setdrift.snapshot.v1alpha1.ReadScope 7 skipped repeated setdrift.snapshot.v1alpha1.SkippedType",
	"setdrift.snapshot.v1alpha1.SkippedType 1 group string",
	"setdrift.snapshot.v1alpha1.SkippedType 2 kind string",
	"setdrift.snapshot.v1alpha1.SkippedType 3 reason enum setdrift.snapshot.v1alpha1.SkipReason",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 1 tool string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 2 repo_url string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 3 path string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 4 chart string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 5 target_revision string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 6 revision string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 7 renderer string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 8 options map string string",
	"setdrift.snapshot.v1alpha1.SourceCoordinates 9 ref string",
	"setdrift.snapshot.v1alpha1.Unread 4 reason enum setdrift.snapshot.v1alpha1.UnreadReason",
}

// schemaRecord is a .fields file, the digest it was written for and the fields that gatekeeper accepts
type schemaRecord struct {
	digest string
	fields map[string]bool
}

// checkPin compares the head schema with the record and the gap, and gives back one message per problem
func checkPin(tag, digest string, head []string, rec schemaRecord, gap, frozen map[string]bool) []string {
	var problems []string
	if rec.digest != digest {
		problems = append(problems, fmt.Sprintf("the chart pins gatekeeper digest %q, but the %s record was written for %q\n"+
			"a new image needs a new gatekeeper, so release a new gatekeeper (gatekeeper-vX.Y.Z tag) and bump tag and digest together, "+
			"then regenerate the record with make gatekeeper-schema", digest, tag, rec.digest))
	}
	headSet := set(head...)
	var added, outside, recorded, gone []string
	for _, f := range head {
		if !rec.fields[f] && !gap[f] {
			added = append(added, f)
		}
	}
	for f := range gap {
		if !frozen[f] {
			outside = append(outside, f)
		}
		if rec.fields[f] {
			recorded = append(recorded, f)
		}
		if !headSet[f] {
			gone = append(gone, f)
		}
	}
	for _, l := range [][]string{outside, recorded, gone} {
		sort.Strings(l)
	}
	if len(added) > 0 {
		problems = append(problems, fmt.Sprintf("the snapshot proto has fields %s doesn't know, new or with a changed type or cardinality, and it locks down on the first snapshot that sets one (extra-field for a new one)\n  %s\n"+
			"release a new gatekeeper from this tree (gatekeeper-vX.Y.Z tag), bump gatekeeper.image in charts/setdrift-agent/values.yaml to it, "+
			"then run make gatekeeper-schema to record its schema", tag, strings.Join(added, "\n  ")))
	}
	if len(outside) > 0 {
		problems = append(problems, fmt.Sprintf("the %s gap has entries that aren't in frozenGap in schema_pin_test.go, and a new field needs a new gatekeeper, not a gap entry\n  %s",
			tag, strings.Join(outside, "\n  ")))
	}
	if len(recorded) > 0 {
		problems = append(problems, fmt.Sprintf("the %s gap lists fields already in the record, take them out\n  %s", tag, strings.Join(recorded, "\n  ")))
	}
	if len(gone) > 0 {
		problems = append(problems, fmt.Sprintf("the %s gap lists fields the snapshot proto no longer has, take them out\n  %s", tag, strings.Join(gone, "\n  ")))
	}
	return problems
}

var (
	versionTag  = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)
	imageDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// gatekeeperTag turns the chart's image tag, like v0.1.1, into the git tag gatekeeper-v0.1.1
func gatekeeperTag(image string) (string, error) {
	if !versionTag.MatchString(image) {
		return "", fmt.Errorf("gatekeeper.image.tag in %s is %q, and it should be a release version like v0.1.1", chartValues, image)
	}
	return "gatekeeper-" + image, nil
}

// pinnedGatekeeper reads the gatekeeper version the chart pins and gives back its git tag, like gatekeeper-v0.1.1, and the image digest
func pinnedGatekeeper(t *testing.T) (string, string) {
	b, err := os.ReadFile(chartValues)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Gatekeeper struct {
			Image struct {
				Tag    string `json:"tag"`
				Digest string `json:"digest"`
			} `json:"image"`
		} `json:"gatekeeper"`
	}
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	tag, err := gatekeeperTag(v.Gatekeeper.Image.Tag)
	if err != nil {
		t.Fatal(err)
	}
	return tag, v.Gatekeeper.Image.Digest
}

// schemaFields lists every field of every message reachable from root, as message, number, name and type, sorted
// a map is one line with its key and value kinds, and its entry message isnt listed apart
func schemaFields(root protoreflect.MessageDescriptor) []string {
	seen := map[protoreflect.FullName]bool{}
	var out []string
	var walk func(m protoreflect.MessageDescriptor)
	walk = func(m protoreflect.MessageDescriptor) {
		if seen[m.FullName()] {
			return
		}
		seen[m.FullName()] = true
		fs := m.Fields()
		for i := 0; i < fs.Len(); i++ {
			f := fs.Get(i)
			out = append(out, fmt.Sprintf("%s %d %s %s", m.FullName(), f.Number(), f.Name(), fieldType(f)))
			switch {
			case f.IsMap():
				if f.MapValue().Message() != nil {
					walk(f.MapValue().Message())
				}
			case f.Message() != nil:
				walk(f.Message())
			}
		}
	}
	walk(root)
	sort.Strings(out)
	return out
}

// fieldType is a field's cardinality and kind, like string, repeated string, optional int64 or map string string
func fieldType(f protoreflect.FieldDescriptor) string {
	switch {
	case f.IsMap():
		return "map " + kindName(f.MapKey()) + " " + kindName(f.MapValue())
	case f.IsList():
		return "repeated " + kindName(f)
	case f.HasOptionalKeyword():
		return "optional " + kindName(f)
	}
	return kindName(f)
}

// kindName is a scalar's kind, or the full name of a message or enum
func kindName(f protoreflect.FieldDescriptor) string {
	switch f.Kind() {
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return string(f.Message().FullName())
	case protoreflect.EnumKind:
		return "enum " + string(f.Enum().FullName())
	}
	return f.Kind().String()
}

// writeRecord reads the snapshot descriptor compiled into the tag's snapshot.pb.go, the schema that gatekeeper was built with
func writeRecord(t *testing.T, tag, digest, record string) {
	if !imageDigest.MatchString(digest) {
		t.Fatalf("gatekeeper.image.digest in %s is %q, and the record needs the digest of the %s image, like sha256 and 64 hex digits", chartValues, digest, tag)
	}
	src, err := exec.Command("git", "show", tag+":"+snapshotPB).Output()
	if err != nil {
		t.Fatalf("git show %s:%s failed (%v), fetch the tag first with git fetch --tags", tag, snapshotPB, err)
	}
	fd := tagDescriptor(t, src)
	var b strings.Builder
	fmt.Fprintf(&b, "# fields %s accepts, from %s at that tag; make gatekeeper-schema writes it\n", tag, snapshotPB)
	fmt.Fprintf(&b, "%s%s\n", digestHeader, digest)
	for _, f := range schemaFields(fd.Messages().ByName("Snapshot")) {
		b.WriteString(f + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(record), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// digestHeader starts the record line naming the image digest the record was written for
const digestHeader = "# digest "

// readRecord reads a .fields file, its digest line and its fields
func readRecord(path string) (schemaRecord, error) {
	fields, err := readSet(path)
	if err != nil {
		return schemaRecord{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return schemaRecord{}, err
	}
	rec := schemaRecord{fields: fields}
	for _, l := range strings.Split(string(b), "\n") {
		if d, ok := strings.CutPrefix(l, digestHeader); ok {
			rec.digest = strings.TrimSpace(d)
		}
	}
	return rec, nil
}

// tagDescriptor finds the raw descriptor constant in a protoc-gen-go file and builds the file descriptor from it
func tagDescriptor(t *testing.T, src []byte) protoreflect.FileDescriptor {
	raw, err := rawDesc(src)
	if err != nil {
		t.Fatal(err)
	}
	fdp := &descriptorpb.FileDescriptorProto{}
	if err := proto.Unmarshal([]byte(raw), fdp); err != nil {
		t.Fatal(err)
	}
	fd, err := tagFile(fdp)
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

// rawDesc gives back the value of the _rawDesc constant in a protoc-gen-go file
func rawDesc(src []byte) (string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), snapshotPB, src, 0)
	if err != nil {
		return "", err
	}
	var raw string
	var found bool
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if found || !ok || len(vs.Names) != 1 || !strings.HasSuffix(vs.Names[0].Name, "_rawDesc") {
			return !found
		}
		found = true
		if len(vs.Values) != 1 {
			err = fmt.Errorf("%s in the tag's snapshot.pb.go has no value", vs.Names[0].Name)
			return false
		}
		raw, err = concat(vs.Values[0])
		return false
	})
	if err != nil {
		return "", err
	}
	if !found || raw == "" {
		return "", fmt.Errorf("no _rawDesc constant in the tag's snapshot.pb.go")
	}
	return raw, nil
}

// tagImports are the only files the tag's descriptor may import, from the well-known types; anything else would resolve against head
var tagImports = map[string]protoreflect.FileDescriptor{
	timestamppb.File_google_protobuf_timestamp_proto.Path(): timestamppb.File_google_protobuf_timestamp_proto,
}

// tagFile builds the tag's file descriptor against a registry of only the imports it needs
func tagFile(fdp *descriptorpb.FileDescriptorProto) (protoreflect.FileDescriptor, error) {
	reg := &protoregistry.Files{}
	for _, dep := range fdp.GetDependency() {
		fd, ok := tagImports[dep]
		if !ok {
			return nil, fmt.Errorf("the tag's snapshot proto imports %s, which this test doesn't resolve, so read that file from the tag too", dep)
		}
		if err := reg.RegisterFile(fd); err != nil {
			return nil, err
		}
	}
	return protodesc.NewFile(fdp, reg)
}

// concat evaluates a constant made of string literals joined with +
func concat(e ast.Expr) (string, error) {
	switch e := e.(type) {
	case *ast.BinaryExpr:
		x, err := concat(e.X)
		if err != nil {
			return "", err
		}
		y, err := concat(e.Y)
		return x + y, err
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			break
		}
		return strconv.Unquote(e.Value)
	}
	return "", fmt.Errorf("the tag's _rawDesc isn't a string constant of literals joined with + (it's a %T), so this test can't read it; "+
		"protoc-gen-go v1.36 and later write the string form", e)
}

// readSet reads one entry per line, skipping blank lines and # comments
func readSet(path string) (map[string]bool, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	set := map[string]bool{}
	sc := bufio.NewScanner(fh)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" && !strings.HasPrefix(l, "#") {
			set[l] = true
		}
	}
	return set, sc.Err()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
