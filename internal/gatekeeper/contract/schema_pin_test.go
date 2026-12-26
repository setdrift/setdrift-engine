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
	"sort"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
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
	tag := pinnedGatekeeper(t)
	record := filepath.Join("testdata", "schema", tag+".fields")
	gap := filepath.Join("testdata", "schema", tag+".gap")
	if *updateSchema {
		writeRecord(t, tag, record)
	}
	known, err := readSet(record)
	if err != nil {
		t.Fatalf("no schema record for the pinned %s: %v\nrun make gatekeeper-schema to write it from the tag", tag, err)
	}
	allowed, err := readSet(gap)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var added, stale []string
	for _, f := range schemaFields(snapshotv1alpha1.File_setdrift_snapshot_v1alpha1_snapshot_proto.Messages().ByName("Snapshot")) {
		if !known[f] && !allowed[f] {
			added = append(added, f)
		}
		delete(allowed, f)
	}
	for f := range allowed {
		stale = append(stale, f)
	}
	sort.Strings(stale)
	if len(added) > 0 {
		t.Errorf("the snapshot proto has fields %s doesnt know, it locks down on the first snapshot that sets one (extra-field):\n  %s\n"+
			"release a new gatekeeper from this tree (gatekeeper-vX.Y.Z tag), bump gatekeeper.image in charts/setdrift-agent/values.yaml to it, "+
			"then run make gatekeeper-schema to record its schema", tag, strings.Join(added, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("%s lists fields the snapshot proto no longer has, take them out:\n  %s", gap, strings.Join(stale, "\n  "))
	}
}

// pinnedGatekeeper reads the gatekeeper version the chart pins and gives back its git tag, like gatekeeper-v0.1.1
func pinnedGatekeeper(t *testing.T) string {
	b, err := os.ReadFile(chartValues)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Gatekeeper struct {
			Image struct {
				Tag string `json:"tag"`
			} `json:"image"`
		} `json:"gatekeeper"`
	}
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(v.Gatekeeper.Image.Tag, "v") {
		t.Fatalf("gatekeeper.image.tag in %s is %q, not a version like v0.1.1", chartValues, v.Gatekeeper.Image.Tag)
	}
	return "gatekeeper-" + v.Gatekeeper.Image.Tag
}

// schemaFields lists every field of every message reachable from root, as message, number and name, sorted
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
			out = append(out, fmt.Sprintf("%s %d %s", m.FullName(), f.Number(), f.Name()))
			if f.Message() != nil {
				walk(f.Message())
			}
		}
	}
	walk(root)
	sort.Strings(out)
	return out
}

// writeRecord reads the snapshot descriptor compiled into the tag's snapshot.pb.go, the schema that gatekeeper was built with
func writeRecord(t *testing.T, tag, record string) {
	src, err := exec.Command("git", "show", tag+":"+snapshotPB).Output()
	if err != nil {
		t.Fatalf("git show %s:%s: %v (fetch the tag first, git fetch --tags)", tag, snapshotPB, err)
	}
	fd := tagDescriptor(t, src)
	var b strings.Builder
	fmt.Fprintf(&b, "# fields %s accepts, from %s at that tag; make gatekeeper-schema writes it\n", tag, snapshotPB)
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

// tagDescriptor finds the raw descriptor constant in a protoc-gen-go file and builds the file descriptor from it
func tagDescriptor(t *testing.T, src []byte) protoreflect.FileDescriptor {
	f, err := parser.ParseFile(token.NewFileSet(), snapshotPB, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	ast.Inspect(f, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || !strings.HasSuffix(vs.Names[0].Name, "_rawDesc") {
			return true
		}
		raw = concat(t, vs.Values[0])
		return false
	})
	if raw == "" {
		t.Fatal("no _rawDesc constant in the tag's snapshot.pb.go")
	}
	fdp := &descriptorpb.FileDescriptorProto{}
	if err := proto.Unmarshal([]byte(raw), fdp); err != nil {
		t.Fatal(err)
	}
	fd, err := protodesc.NewFile(fdp, protoregistry.GlobalFiles)
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

// concat evaluates a constant made of string literals joined with +
func concat(t *testing.T, e ast.Expr) string {
	switch e := e.(type) {
	case *ast.BinaryExpr:
		return concat(t, e.X) + concat(t, e.Y)
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	t.Fatalf("the _rawDesc constant isnt string literals joined with +: %T", e)
	return ""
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
