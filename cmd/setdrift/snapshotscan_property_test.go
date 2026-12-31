// tests the one property snapshot scan holds for every input, a value in it is listed, or the scan says what it didnt read whole, never clean
// the inputs cross each kind of file scan reads with each bound it has, each way a file is broken and each place a value sits

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// scanCase is one input, the kind of file, the bound its past, how its broken, and where its value is
type scanCase struct{ kind, over, broken, place string }

// the four dimensions, a case that cant be built, like a comment in protobuf, is left out by body
var (
	scanKinds  = []string{"yaml", "yml", "redacted", "json", "snapshot.json", "txt", "pb", "pb.zst", "pb-json"}
	scanBounds = []string{"none", "bytes", "values", "textcap", "snapshotcap"}
	scanBreaks = []string{"no", "syntax", "twice"}
	scanPlaces = []string{"nowhere", "named", "pattern", "comment", "outside"}
)

// the made-up values, one found by its key and one by its shape
const (
	namedValue   = "Hunter2Hunter2"
	patternValue = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
)

// body builds the case's file, false when the kind has no such case
func (c scanCase) body(t *testing.T, docLimit, textLimit, snapshotLimit int) ([]byte, bool) {
	t.Helper()
	isProto := c.kind == "pb" || c.kind == "pb.zst"
	isYAML := c.kind == "yaml" || c.kind == "yml" || c.kind == "redacted"
	switch {
	case c.place == "comment" && !isYAML && c.kind != "txt":
		return nil, false
	case c.kind == "txt" && (c.broken != "no" || c.over == "bytes" || c.over == "values"):
		return nil, false
	}
	// the bulk that takes it past the bound, set before the value so reaching it means reading past the bulk
	bulk := `"v"`
	switch c.over {
	case "bytes":
		bulk = `"` + strings.Repeat("a", docLimit+1) + `"`
	case "values":
		bulk = "[" + strings.Repeat("0,", 11_000) + "0]"
	case "textcap":
		bulk = `"` + strings.Repeat("a", textLimit+1) + `"`
	case "snapshotcap":
		bulk = `"` + strings.Repeat("a", snapshotLimit+1) + `"`
	}
	key, value := "note", "acme"
	switch c.place {
	case "named":
		key, value = "password", namedValue
	case "pattern":
		value = patternValue
	}
	outside := ""
	if c.place == "outside" {
		outside = patternValue
	}
	// a protobuf zstd file is small on disk whatever it holds, so its bound is what it decompresses to, which seal holds, not scan
	if c.kind == "pb.zst" && c.over == "snapshotcap" {
		return nil, false
	}
	if isYAML {
		b := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop}\ndata:\n  pad: " + bulk + "\n"
		if c.place == "comment" {
			b += "  other: acme # password: " + namedValue + "\n"
		}
		b += "  " + key + ": " + value + "\n"
		switch c.broken {
		case "syntax":
			b += "  x: [\n"
		case "twice":
			b += "  " + key + ": x\n"
		}
		if outside != "" {
			b += "---\nnote: " + outside + "\n"
		}
		return []byte(b), true
	}
	if c.kind == "txt" {
		b := strings.Repeat("acme shop\n", 2)
		if c.over != "none" {
			b += "pad: " + bulk + "\n"
		}
		switch c.place {
		case "comment":
			b += "# password: " + namedValue + "\n"
		case "outside":
			b += "note: " + outside + "\n"
		default:
			b += key + ": " + value + "\n"
		}
		return []byte(b), true
	}
	manifest := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"pad":` + bulk + `,"` + key + `":"` + value + `"`
	if c.broken == "twice" {
		manifest += `,"` + key + `":"x"`
	}
	manifest += "}}"
	if c.broken == "syntax" {
		manifest = strings.TrimSuffix(manifest, "}}")
	}
	if isProto {
		s := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Id: outside, Resources: []*snapshotv1alpha1.Resource{{ManifestJson: manifest}}}
		b, err := proto.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if c.kind == "pb.zst" {
			if b, err = snapshot.Compress(b); err != nil {
				t.Fatal(err)
			}
		}
		return b, true
	}
	if c.kind == "json" {
		if outside != "" {
			return []byte(`{"apiVersion":"v1","kind":"List","items":[` + manifest + `],"note":"` + outside + `"}`), true
		}
		return []byte(manifest), true
	}
	return []byte(`{"schemaVersion":"` + snapshot.SchemaVersion + `","id":"` + outside + `","resources":[{"manifest":` + manifest + `}]}`), true
}

// file is the case's file name
func (c scanCase) file() string {
	switch c.kind {
	case "redacted":
		return "cm.yaml.redacted"
	case "snapshot.json":
		return "snapshot.json"
	case "pb-json":
		return "s.pb"
	case "pb", "pb.zst":
		return "s." + c.kind
	}
	return "cm." + c.kind
}

// whole tells if scan reads all of the case as its kind is read, so it can call it clean, one past a bound or broken isnt
func (c scanCase) whole() bool { return c.broken == "no" && c.over == "none" }

// check that for every case the value is listed, or the scan says it didnt read it whole, that its clean only when it read it all and found nothing
// and that no value is ever printed
func TestSnapshotScanProperty(t *testing.T) {
	underCeiling(t, 512, scanProperty)
}

func scanProperty(t *testing.T) {
	// the bound on values is lowered too, so its cases stay small
	lowerCap(t, &nodeCap, 10_000)
	oldDoc, oldText, oldSnapshot := docCap, textCap, snapshotCap
	t.Cleanup(func() { docCap, textCap, snapshotCap = oldDoc, oldText, oldSnapshot })
	ran := 0
	for _, kind := range scanKinds {
		for _, over := range scanBounds {
			// the bounds are lowered so the cases stay small, docCap is above the values bound where thats the one crossed
			docCap, textCap, snapshotCap = 64<<10, 256<<10, 1<<20
			if over == "values" {
				docCap, textCap, snapshotCap = 3<<20, 8<<20, 16<<20
			}
			var failed []string
			for _, broken := range scanBreaks {
				for _, place := range scanPlaces {
					c := scanCase{kind, over, broken, place}
					b, ok := c.body(t, int(docCap), int(textCap), int(snapshotCap))
					if !ok {
						continue
					}
					ran++
					if why := c.check(t, b); why != "" {
						failed = append(failed, broken+"/"+place+": "+why)
					}
				}
			}
			if len(failed) > 0 {
				t.Errorf("%s past %s:\n  %s", kind, over, strings.Join(slices.Compact(failed), "\n  "))
			}
		}
	}
	t.Logf("%d cases", ran)
}

// check scans the case's file under a directory and says how it broke the property, empty when it held
func (c scanCase) check(t *testing.T, b []byte) string {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{c.file(): string(b)})
	stdout, stderr, err := runCmd(t, "snapshot", "scan", "--strict", dir)
	out := stdout + stderr
	if err != nil {
		out += err.Error()
	}
	if strings.Contains(out, "Hunter2") || strings.Contains(out, "ghp_a") {
		return "a value was printed"
	}
	clean := strings.Contains(stderr, "no value looks like a credential")
	var ee *exitError
	planted := c.place != "nowhere"
	switch {
	case planted && clean:
		return "called clean with a value in it"
	case planted && err == nil:
		return "exit 0 under --strict with a value in it"
	case planted && c.whole() && stdout == "":
		return "read whole and the value wasnt listed"
	case !planted && c.whole() && (!clean || err != nil):
		return fmt.Sprintf("read whole with no value, and not clean: clean %v, failed %v", clean, errors.As(err, &ee) || err != nil)
	case !planted && !c.whole() && clean:
		return "called clean without reading it whole"
	case !planted && !c.whole() && err == nil:
		return "exit 0 under --strict without reading it whole"
	}
	// past a bound of its own, a value by its name or shape is still found in the lines, unless the file is past what scan reads at all
	if planted && c.over != "none" && c.over != "snapshotcap" && c.broken == "no" && stdout == "" {
		return "past a bound and the value wasnt found in its lines"
	}
	return ""
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
