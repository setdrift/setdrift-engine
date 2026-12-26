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
	dir := filepath.Join("testdata", "schema")
	if *updateSchema {
		writeRecord(t, tag, digest, filepath.Join(dir, tag+".fields"))
	}
	head := schemaFields(snapshotv1alpha1.File_setdrift_snapshot_v1alpha1_snapshot_proto.Messages().ByName("Snapshot"))
	problems, err := pinProblems(dir, tag, digest, head, set(frozenGap...))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// pinProblems reads the pinned tag's record and gap from dir and checks head against them and against the other records
func pinProblems(dir, tag, digest string, head []string, frozen map[string]bool) ([]string, error) {
	rec, err := readRecord(filepath.Join(dir, tag+".fields"))
	if err != nil {
		return nil, fmt.Errorf("no schema record for the pinned %s (%v)\nrun make gatekeeper-schema to write it from the tag", tag, err)
	}
	gap, err := readSet(filepath.Join(dir, tag+".gap"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	problems := checkPin(tag, digest, head, rec, gap, frozen)
	if err := digestReused(dir, tag, digest); err != nil {
		problems = append(problems, err.Error())
	}
	return problems, nil
}

// digestReused fails when another tag's record in dir has the pinned digest
// the chart runs repository@digest, so a tag bumped without its digest still runs the old gatekeeper
func digestReused(dir, tag, digest string) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*.fields"))
	if err != nil {
		return err
	}
	var others []string
	for _, p := range paths {
		other := strings.TrimSuffix(filepath.Base(p), ".fields")
		if other == tag {
			continue
		}
		rec, err := readRecord(p)
		if err != nil {
			return err
		}
		if rec.digest == digest {
			others = append(others, other)
		}
	}
	if len(others) == 0 {
		return nil
	}
	sort.Strings(others)
	return fmt.Errorf("the chart pins %s at digest %s, and the %s record has that digest too\n"+
		"the tag changed but the digest didn't, and the chart runs the image by digest, so the cluster still runs the old gatekeeper\n"+
		"bump gatekeeper.image tag and digest together in %s, then run make gatekeeper-schema",
		tag, digest, strings.Join(others, " and "), chartValues)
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

// schemaRecord is a .fields file, the tag and digest it was written for and the fields that gatekeeper accepts
type schemaRecord struct {
	tag    string
	digest string
	fields map[string]bool
}

// checkPin compares the head schema with the record and the gap, and gives back one message per problem
func checkPin(tag, digest string, head []string, rec schemaRecord, gap, frozen map[string]bool) []string {
	var problems []string
	switch {
	case digest == "":
		problems = append(problems, fmt.Sprintf("the chart pins %s with no gatekeeper.image.digest in %s\n"+
			"a digest is required, because the chart runs the image by digest\n"+
			"set the digest of the %s image, then run make gatekeeper-schema", tag, chartValues, tag))
	case rec.digest != digest:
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
		problems = append(problems, fmt.Sprintf("the snapshot proto has fields %s doesn't know, new or with a changed type or cardinality\n  %s\n"+
			"a new field, or a type change the wire can't carry, locks down the first snapshot that sets it (extra-field, or not-a-snapshot for bytes the old type can't parse, like bad UTF-8)\n"+
			"a rename or a wire-compatible change may not lock down, but it still needs a new gatekeeper\n"+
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
	if err := digestReused(filepath.Dir(record), tag, digest); err != nil {
		t.Fatalf("not writing the %s record\n%v", tag, err)
	}
	if err := digestChanged(record, tag, digest); err != nil {
		t.Fatalf("not writing the %s record\n%v", tag, err)
	}
	src, err := exec.Command("git", "show", tag+":"+snapshotPB).Output()
	if err != nil {
		t.Fatalf("git show %s:%s failed (%v), fetch the tag first with git fetch --tags", tag, snapshotPB, err)
	}
	fd := tagDescriptor(t, src)
	var b strings.Builder
	fmt.Fprintf(&b, "%s%s accepts, from %s at that tag; make gatekeeper-schema writes it\n", tagHeader, tag, snapshotPB)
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

// digestChanged fails when the record already exists and was written for a different digest
// a rebuilt image under the same tag is a different gatekeeper, so update mustn't quietly re-record it
// a record it can't read is left for update to write again, as readRecord's error says
func digestChanged(record, tag, digest string) error {
	if _, err := os.Stat(record); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	rec, err := readRecord(record)
	if err != nil || rec.digest == "" || rec.digest == digest {
		return nil
	}
	return fmt.Errorf("the %s record was written for digest %s, and the chart now pins %s\n"+
		"a different image needs a new gatekeeper tag, so release one and bump tag and digest together in %s\n"+
		"to re-record a rebuilt image on purpose, delete %s first, then run make gatekeeper-schema",
		tag, rec.digest, digest, chartValues, record)
}

// tagHeader and digestHeader start the record lines naming the tag and the image digest the record was written for
const (
	tagHeader    = "# fields "
	digestHeader = "# digest "
)

// readRecord reads a .fields file, its tag and digest lines and its fields, and checks the tag matches the file name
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
		if h, ok := strings.CutPrefix(l, tagHeader); ok && rec.tag == "" {
			rec.tag, _, _ = strings.Cut(h, " ")
		}
	}
	if want := strings.TrimSuffix(filepath.Base(path), ".fields"); rec.tag != want {
		return schemaRecord{}, fmt.Errorf("%s says it's the record for %q, and its file name says %q, so run make gatekeeper-schema to write it again", path, rec.tag, want)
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
