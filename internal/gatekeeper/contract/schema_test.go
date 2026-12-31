// tests a gatekeeper knows every snapshot field the agent can send, since Check locks down on a field its compiled-in schema doesn't have
// testdata/schema holds, for each gatekeeper release, the fields its image was built with, written from the tagged source

package contract

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// schemaDir holds one record per gatekeeper release, gatekeeper-v0.2.1.txt and the like
const schemaDir = "testdata/schema"

// schemaRecord is the fields one gatekeeper knows and the contract it checks
type schemaRecord struct {
	contract int
	fields   []string
}

// snapshotFields gives back every field reachable from Snapshot, as message, number and name, sorted
// the gatekeeper tells an unknown field by its number in a message it knows, so the number is what the records compare
func snapshotFields() []string {
	var out []string
	seen := map[protoreflect.FullName]bool{}
	var walk func(md protoreflect.MessageDescriptor)
	walk = func(md protoreflect.MessageDescriptor) {
		if seen[md.FullName()] {
			return
		}
		seen[md.FullName()] = true
		fields := md.Fields()
		for i := range fields.Len() {
			fd := fields.Get(i)
			out = append(out, fmt.Sprintf("%s %d %s", md.FullName(), fd.Number(), fd.Name()))
			if fd.IsMap() {
				fd = fd.MapValue()
			}
			if m := fd.Message(); m != nil {
				walk(m)
			}
		}
	}
	walk((&snapshotv1alpha1.Snapshot{}).ProtoReflect().Descriptor())
	slices.Sort(out)
	return out
}

// formatRecord writes a record the way readRecord reads it
func formatRecord(name string, contract int, fields []string) string {
	return fmt.Sprintf("# the snapshot fields %s knows, written by SCHEMA_RECORD=%s go test ./internal/gatekeeper/contract -run TestSchemaRecord at its tag\ncontract %d\n%s\n",
		name, name, contract, strings.Join(fields, "\n"))
}

func readRecord(t *testing.T, name string) (schemaRecord, bool) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(schemaDir, name+".txt"))
	if os.IsNotExist(err) {
		return schemaRecord{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var r schemaRecord
	r.contract = -1
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		switch {
		case strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, "contract "):
			if r.contract, err = strconv.Atoi(strings.TrimPrefix(line, "contract ")); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		default:
			r.fields = append(r.fields, line)
		}
	}
	if r.contract < 0 || len(r.fields) == 0 {
		t.Fatalf("%s has no contract line or no fields", name)
	}
	return r, true
}

// unknownTo gives back the fields the agent's schema has that the record doesn't
func unknownTo(r schemaRecord) []string {
	var out []string
	for _, f := range snapshotFields() {
		if !slices.Contains(r.fields, f) {
			out = append(out, f)
		}
	}
	return out
}

// gatekeeperVersion is the version in a record's name, or ok false for a name that isn't one
var gatekeeperVersion = regexp.MustCompile(`^gatekeeper-v([0-9]+)\.([0-9]+)\.([0-9]+)$`)

// newestRecord gives back the name of the record of the newest gatekeeper version
func newestRecord(t *testing.T) string {
	t.Helper()
	entries, err := os.ReadDir(schemaDir)
	if err != nil {
		t.Fatal(err)
	}
	var newest string
	var best [3]int
	for _, e := range entries {
		name := strings.TrimSuffix(e.Name(), ".txt")
		m := gatekeeperVersion.FindStringSubmatch(name)
		if m == nil {
			t.Fatalf("%s isn't named for a gatekeeper version", e.Name())
		}
		var v [3]int
		for i := range v {
			v[i], _ = strconv.Atoi(m[i+1])
		}
		if newest == "" || slices.Compare(v[:], best[:]) > 0 {
			newest, best = name, v
		}
	}
	if newest == "" {
		t.Fatal("no schema records")
	}
	return newest
}

// check a gatekeeper release's record is the schema and contract of the commit it's tagged on, so the records hold what each image was built with
// on a gatekeeper-v* tag, CI fails here until testdata/schema holds the record, see docs/contributing/releasing.md; SCHEMA_RECORD=<tag> writes it
func TestSchemaRecord(t *testing.T) {
	if name := os.Getenv("SCHEMA_RECORD"); name != "" {
		if !gatekeeperVersion.MatchString(name) {
			t.Fatalf("SCHEMA_RECORD %q isn't a gatekeeper tag, like gatekeeper-v0.2.2", name)
		}
		if err := os.WriteFile(filepath.Join(schemaDir, name+".txt"), []byte(formatRecord(name, ContractVersion, snapshotFields())), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	name, release := strings.CutPrefix(os.Getenv("GITHUB_REF"), "refs/tags/")
	if !release || !gatekeeperVersion.MatchString(name) {
		t.Skip("runs on a gatekeeper-v* tag")
	}
	r, ok := readRecord(t, name)
	if !ok {
		t.Fatalf("no %s/%s.txt: write it with SCHEMA_RECORD=%s before tagging", schemaDir, name, name)
	}
	if r.contract != ContractVersion || !slices.Equal(r.fields, snapshotFields()) {
		t.Fatalf("%s/%s.txt isn't this commit's schema and contract %d: write it again with SCHEMA_RECORD=%s", schemaDir, name, ContractVersion, name)
	}
}

// check a field added since the newest gatekeeper release comes with a higher ContractVersion
// a gatekeeper clears an extra-field lockdown an older contract saved only when its own contract is higher, so without the bump an install that locked down on the field stays locked after the upgrade
func TestNewFieldBumpsContract(t *testing.T) {
	name := newestRecord(t)
	r, _ := readRecord(t, name)
	if added := unknownTo(r); len(added) > 0 && ContractVersion <= r.contract {
		t.Errorf("the snapshot has fields %s doesn't know, so ContractVersion must be above its %d:\n%s", name, r.contract, strings.Join(added, "\n"))
	}
}

// check the chart's default gatekeeper knows every snapshot field, the default split install locks down on its first snapshot otherwise
// on a release, CI runs on the version tag and this fails until the gatekeeper is released and the chart pins it, see docs/contributing/releasing.md
// on any other run it says which fields would fail the release, without failing, since main is ahead of the gatekeeper between its tag and the chart's pin
func TestDefaultGatekeeperKnowsSchema(t *testing.T) {
	values, err := os.ReadFile("../../../charts/setdrift-agent/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)\ngatekeeper:\n  image:\n.*?\n    tag: (\S+)\n`).FindSubmatch(values)
	if m == nil {
		t.Fatal("values.yaml has no gatekeeper.image.tag")
	}
	name := "gatekeeper-" + string(m[1])
	r, ok := readRecord(t, name)
	if !ok {
		t.Fatalf("the chart's default gatekeeper %s has no %s/%s.txt", m[1], schemaDir, name)
	}
	unknown := unknownTo(r)
	if len(unknown) == 0 {
		return
	}
	msg := fmt.Sprintf("the chart's default gatekeeper %s locks down on fields it doesn't know: release the gatekeeper and pin it in the chart first\n%s", m[1], strings.Join(unknown, "\n"))
	if version, release := strings.CutPrefix(os.Getenv("GITHUB_REF"), "refs/tags/"); release && strings.HasPrefix(version, "v") {
		t.Fatal(msg)
	}
	t.Skip("a release would fail here: " + msg)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
