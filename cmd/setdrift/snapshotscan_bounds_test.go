// tests the bounds of snapshot scan, what is too big to parse is read as text, listed, and never called clean

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"setdrift.io/setdrift-engine/internal/testguard"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/internal/cputime"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// asTextOnly is how scan says something was too big to parse
const asTextOnly = ", not parsed, only read line by line as text"

// protoSnapshot takes resources and gives back a snapshot of them as protobuf
func protoSnapshot(t *testing.T, resources ...*snapshotv1alpha1.Resource) []byte {
	t.Helper()
	b, err := proto.Marshal(&snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Resources: resources})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// scanBytes writes body as name in its own directory and scans it
func scanBytes(t *testing.T, name string, body []byte) (stdout, stderr string, err error) {
	t.Helper()
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{name: string(body)})
	return runCmd(t, "snapshot", "scan", dir)
}

// lowerCap sets a cap for one test
func lowerCap[T int | int64](t *testing.T, limit *T, to T) {
	t.Helper()
	old := *limit
	*limit = to
	t.Cleanup(func() { *limit = old })
}

// check that a .pb.zst manifest too big to parse, over docCap or nodeCap, is named and read as text, so a value after the bulk is still found
func TestSnapshotScanBigManifest(t *testing.T) {
	underCeiling(t, 256, bigManifest)
}

func bigManifest(t *testing.T) {
	lowerCap(t, &docCap, 1<<20)
	lowerCap(t, &nodeCap, 10_000)
	head := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"x":`
	tail := `,"password":"Hunter2Hunter2"}}`
	for name, c := range map[string]struct{ manifest, over string }{
		"zeros":  {head + "[" + strings.Repeat("0,", 600_000) + "0]" + tail, "over 1 MiB"},
		"string": {head + `"` + strings.Repeat("a", 2<<20) + `"` + tail, "over 1 MiB"},
		"nodes":  {head + "[" + strings.Repeat("0,", 20_000) + "0]" + tail, "over 10000 values"},
	} {
		zst, err := snapshot.Compress(protoSnapshot(t, &snapshotv1alpha1.Resource{ManifestJson: c.manifest}))
		if err != nil {
			t.Fatal(err)
		}
		stdout, stderr, err := scanBytes(t, "s.pb.zst", zst)
		wantExit1(t, name, err)
		if want := "resource 1's manifest is " + c.over + asTextOnly; !strings.Contains(stderr, want) {
			t.Errorf("%s: stderr lacks %q: %q", name, want, stderr)
		}
		if !strings.Contains(stdout, "resource 1's manifest, line 1") {
			t.Errorf("%s: the value wasn't found: %q", name, stdout)
		}
		noFake(t, name, stdout, stderr)
	}
}

// check that a snapshot's manifests past manifestsCap together are read as text and named, and its values outside them past textCap too
func TestSnapshotScanManifestsTotal(t *testing.T) {
	lowerCap(t, &manifestsCap, 100)
	clean := &snapshotv1alpha1.Resource{ManifestJson: `{"kind":"ConfigMap","metadata":{"name":"a"},"data":{"k":"` + strings.Repeat("v", 30) + `"}}`}
	secret := &snapshotv1alpha1.Resource{ManifestJson: `{"kind":"ConfigMap","data":{"password":"Hunter2Hunter2"}}`}
	stdout, stderr, err := scanBytes(t, "s.pb", protoSnapshot(t, clean, clean, secret))
	wantExit1(t, "total", err)
	if want := "the manifests from resource 2 on are past 0 MiB together" + asTextOnly; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q: %q", want, stderr)
	}
	if !strings.Contains(stdout, "resource 3's manifest, line 1") {
		t.Errorf("stdout = %q", stdout)
	}
	noFake(t, "total", stdout, stderr)

	lowerCap(t, &textCap, 1<<10)
	named := &snapshotv1alpha1.Resource{ManifestJson: `{"kind":"ConfigMap"}`, Name: strings.Repeat("a", 2<<10) + " ghp_abcdefghijklmnopqrstuvwxyz0123456789"}
	stdout, stderr, err = scanBytes(t, "s.pb", protoSnapshot(t, named))
	wantExit1(t, "rest", err)
	if want := "the values outside its manifests are over 0 MiB" + asTextOnly; !strings.Contains(stderr, want) {
		t.Errorf("stderr lacks %q: %q", want, stderr)
	}
	if !strings.Contains(stdout, "the snapshot, outside its manifests, line ") {
		t.Errorf("stdout = %q", stdout)
	}
	noFake(t, "rest", stdout, stderr)
}

// check that an uncompressed protobuf .pb over docCap is parsed, as only the readable JSON is held to it
func TestSnapshotScanBigProtobuf(t *testing.T) {
	lowerCap(t, &docCap, 1<<10)
	var rs []*snapshotv1alpha1.Resource
	for range 40 {
		rs = append(rs, &snapshotv1alpha1.Resource{ManifestJson: `{"kind":"ConfigMap","metadata":{"name":"a"},"data":{"k":"v"}}`})
	}
	rs = append(rs, &snapshotv1alpha1.Resource{ManifestJson: `{"kind":"ConfigMap","data":{"password":"Hunter2Hunter2"}}`})
	stdout, stderr, err := scanBytes(t, "s.pb", protoSnapshot(t, rs...))
	wantExit1(t, "pb", err)
	if strings.Contains(stderr, "not parsed") || !strings.Contains(stdout, "data.password") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
}

// check that a List over docCap, as kubectl get -o yaml writes one, still has its cleartext Secret found, and is listed as not parsed
func TestSnapshotScanBigList(t *testing.T) {
	underCeiling(t, 256, bigList)
}

func bigList(t *testing.T) {
	lowerCap(t, &docCap, 1<<20)
	item := "- apiVersion: v1\n  kind: ConfigMap\n  data:\n    blob: " + strings.Repeat("a", 64<<10) + "\n"
	secret := "- apiVersion: v1\n  kind: Secret\n  stringData:\n    password: Hunter2Hunter2\n"
	list := "apiVersion: v1\nkind: List\nitems:\n" + strings.Repeat(item, 17) + secret
	stdout, stderr, err := scanBytes(t, "all.yaml", []byte(list))
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != 1 {
		t.Errorf("list: err = %v, want exit status 1 and no error, as hits were found", err)
	}
	if !strings.Contains(stderr, "all.yaml (the document is over 1 MiB"+asTextOnly+")") || !strings.Contains(stdout, "document 1, line ") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
	noFake(t, "list", stdout, stderr)
	// with nothing to find, it still isnt called clean
	_, stderr, err = scanBytes(t, "ok.yaml", []byte("a: "+strings.Repeat("a", 2<<20)+"\n"))
	if strings.Contains(stderr, "no value looks like a credential") {
		t.Errorf("said clean: err = %v, stderr = %q", err, stderr)
	}
}

// check that a file over textCap is still read as text and listed, a binary one isnt read, and a clean one isnt called clean
func TestSnapshotScanBigTextFile(t *testing.T) {
	lowerCap(t, &textCap, 1<<10)
	pad := strings.Repeat("# acme\n", 200)
	for name, hint := range map[string]string{"cm.yaml": "", "app.env": "", "snap.json": ", scan its .pb.zst instead"} {
		body := pad + "password: Hunter2Hunter2\n"
		if hint != "" {
			body += `"schemaVersion": "setdrift.snapshot.v1alpha1"` + "\n"
		}
		stdout, stderr, err := scanBytes(t, name, []byte(body))
		wantExit1(t, name, err)
		if want := name + " (the file is over 0 MiB" + asTextOnly + hint + ")"; !strings.Contains(stderr, want) {
			t.Errorf("%s: stderr lacks %q: %q", name, want, stderr)
		}
		if !strings.Contains(stdout, "line 201") {
			t.Errorf("%s: stdout = %q", name, stdout)
		}
		noFake(t, name, stdout, stderr)
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"cm.yaml": pad, "ok.txt": "acme\n", "logo.png": "\x00" + pad})
	_, stderr, err := runCmd(t, "snapshot", "scan", dir)
	if err != nil || !strings.Contains(stderr, "1 file scanned, nothing found in what was read") || strings.Contains(stderr, "no value looks like") || !strings.Contains(stderr, "logo.png (over 0 MiB)") {
		t.Errorf("err = %v, stderr = %q", err, stderr)
	}
	var ee *exitError
	if _, _, err := runCmd(t, "snapshot", "scan", "--strict", dir); !errors.As(err, &ee) || ee.code != 1 {
		t.Errorf("--strict: err = %v", err)
	}
	if _, _, err := runCmd(t, "snapshot", "scan", filepath.Join(dir, "cm.yaml")); err == nil || !strings.Contains(err.Error(), "cm.yaml: the file is over 0 MiB"+asTextOnly) {
		t.Errorf("named: err = %v", err)
	}
}

// check that a snapshot's real readable JSON over docCap, its schema version last, is pointed to the .pb.zst, and a .pb of it isnt
func TestSnapshotScanBigReadableSnapshot(t *testing.T) {
	heavy(t)
	lowerCap(t, &docCap, 1<<20)
	b, err := snapshot.MarshalInspectJSON(&snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Resources: []*snapshotv1alpha1.Resource{
		{ManifestJson: `{"kind":"ConfigMap","data":{"pad":"` + strings.Repeat("a", 1<<20) + `"}}`},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if at := bytes.Index(b, []byte("schemaVersion")); at < 4096 {
		t.Fatalf("schemaVersion is at %d, this test wants it past the first 4 KiB", at)
	}
	_, stderr, _ := scanBytes(t, "snapshot.json", b)
	if !strings.Contains(stderr, "scan its .pb.zst instead") {
		t.Errorf("stderr = %q", stderr)
	}
	_, stderr, _ = scanBytes(t, "s.pb", b)
	if !strings.Contains(stderr, "readable JSON is over 1 MiB") || strings.Contains(stderr, ".pb.zst") {
		t.Errorf(".pb: stderr = %q", stderr)
	}
	// its lines are read as text, so a value in it is still found
	stdout, _, err := scanBytes(t, "s.pb", []byte("{\n"+`"password": "Hunter2Hunter2",`+strings.Repeat(" ", 1<<20)+"}"))
	wantExit1(t, ".pb text", err)
	if !strings.Contains(stdout, "line 2  read as text") {
		t.Errorf(".pb: stdout = %q", stdout)
	}
}

// check that a document of exactly docCap is parsed and one byte more isnt, and the same for its values and nodeCap
func TestTooBig(t *testing.T) {
	lowerCap(t, &docCap, 64)
	if why := tooBig([]byte(strings.Repeat("a", 64))); why != "" {
		t.Errorf("at docCap: %q", why)
	}
	if why := tooBig([]byte(strings.Repeat("a", 65))); why == "" {
		t.Error("over docCap wasn't refused")
	}
	lowerCap(t, &nodeCap, 4)
	// each way a value is set apart, five of each
	for _, sep := range []string{"\n", "\r", "\r\n", "[", ":", "- ", "-\t", "\u0085", "\u2028", "\u2029"} {
		if why := tooBig([]byte(strings.Repeat(sep, 4))); why != "" {
			t.Errorf("%q four times: %q", sep, why)
		}
		if why := tooBig([]byte(strings.Repeat(sep, 5))); why != "over 4 values" {
			t.Errorf("%q five times: %q", sep, why)
		}
	}
}

// check that a comma past the colons counts twice, as a flow mapping's entry with no value is two
func TestTooBigCommas(t *testing.T) {
	lowerCap(t, &nodeCap, 6)
	for doc, over := range map[string]bool{",,,": false, ",,,,": true, ",:,:,:": false, ",:,:,:,": true} {
		if why := tooBig([]byte(doc)); (why != "") != over {
			t.Errorf("%q: %q", doc, why)
		}
	}
}

// check that a mapping's opening, { or a ? key, counts three, as it is a map, a key and a value
func TestTooBigMappings(t *testing.T) {
	lowerCap(t, &nodeCap, 5)
	for _, sep := range []string{"{", "? "} {
		if why := tooBig([]byte(sep)); why != "" {
			t.Errorf("%q once: %q", sep, why)
		}
		if why := tooBig([]byte(strings.Repeat(sep, 2))); why == "" {
			t.Errorf("%q twice wasn't refused", sep)
		}
	}
}

// linesOf gives the hits textLines finds in b
func linesOf(b []byte) []scanHit {
	var out scanOut
	textLines(&out, "x", b)
	return out.hits
}

// commentsOf gives the hits commentHits finds in b
func commentsOf(b []byte) []scanHit {
	var out scanOut
	commentHits(&out, "x", b)
	return out.hits
}

// check that a line too long to parse whole is read in windows, a key and value in the middle or across two windows is still found
func TestSnapshotScanLongLine(t *testing.T) {
	step := longLine - lineOverlap
	for name, at := range map[string]int{"middle": step + 100, "across": longLine - 12, "last": 3 * step} {
		line := `[` + strings.Repeat("0", at) + `,{"password":"Hunter2Hunter2"},` + strings.Repeat("0", 100) + `]`
		// checking if its found, on its line, by its key's name, and each rule once, a value read in two windows isnt listed twice
		hits := linesOf([]byte(line))
		whys := map[string]bool{}
		for _, h := range hits {
			whys[h.why] = true
		}
		if len(hits) == 0 || hits[0].object != "line 1" || len(whys) != len(hits) || !whys["secret-like key password"] {
			t.Errorf("%s: %d hits %v", name, len(hits), hits)
		}
	}
	// a long value under its name, as YAML writes it
	if hits := linesOf([]byte("a: 1\r\npassword: " + strings.Repeat("Hunter2", 20000))); len(hits) == 0 || hits[0].object != "line 2" {
		t.Errorf("long value: %v", hits)
	}
}

// check that a long line is read in windows, so a rule it hits twice is listed once, and a lone key in a middle window is read under its name
func TestSnapshotScanLongLineWindows(t *testing.T) {
	pair := `,{"password":"Hunter2Hunter2"}`
	seen := map[string]int{}
	for _, h := range linesOf([]byte(`[0` + pair + strings.Repeat(",0", longLine) + pair + `]`)) {
		seen[h.why]++
	}
	for why, n := range seen {
		if n != 1 {
			t.Errorf("%q listed %d times", why, n)
		}
	}
	// a plain value under a secret-like name, which only its key tells
	hits := linesOf([]byte(`[` + strings.Repeat("0,", longLine) + `{"API_TOKEN":"no way"},` + strings.Repeat("0,", 100) + `0]`))
	if len(hits) == 0 {
		t.Error("the value under its name wasn't found")
	}
}

// check that documents refuses a document too big to parse, as it gives back parsed parts only
func TestSnapshotScanDocumentsTooBig(t *testing.T) {
	lowerCap(t, &docCap, 4)
	// invoking documents, its defined in snapshotscan.go
	if _, err := documents([]byte("a: acme\n")); err == nil {
		t.Error("no error")
	}
}

// check that a document too big to parse is given before the next is read
func TestEachDocumentBigInOrder(t *testing.T) {
	lowerCap(t, &docCap, 16)
	var order []bool
	_, _, err := eachDocument([]byte("a: "+strings.Repeat("a", 20)+"\n---\nb: 1\n"), func(pt docPart) { order = append(order, pt.text != nil) })
	if err != nil || len(order) != 2 || !order[0] {
		t.Errorf("err = %v, parts given, each as text or not = %v", err, order)
	}
}

// check that eachDocument gives each document's parts before reading the next, so only one parse is held at a time
func TestEachDocumentStreams(t *testing.T) {
	given := 0
	// invoking eachDocument, its defined in snapshotscan.go
	_, _, err := eachDocument([]byte("a: 1\n---\nb: [\n"), func(docPart) { given++ })
	if err == nil || given != 1 {
		t.Errorf("err = %v, parts given before it = %d, want 1", err, given)
	}
}

// check that readCapped judges the path before opening it, a link is refused unopened, even one to a file it could read
func TestReadCappedNeverOpensALink(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"cm.yaml": "a: 1\n"})
	link := filepath.Join(dir, "link.yaml")
	if err := os.Symlink(filepath.Join(dir, "cm.yaml"), link); err != nil {
		t.Skip(err)
	}
	// invoking readCapped, its defined in snapshotscan.go
	if b, why, err := readCapped(link, textCap); b != nil || why != specialFile || err != nil {
		t.Errorf("got %d bytes, %q, %v", len(b), why, err)
	}
}

// check that a manifestJson in a readable snapshot, its commas written as escapes so the document counts few values, is still held to nodeCap
func TestSnapshotScanEscapedManifestJSON(t *testing.T) {
	lowerCap(t, &nodeCap, 50)
	js := `{\"kind\":\"ConfigMap\",\"data\":{\"password\":\"Hunter2Hunter2\",\"x\":\u005b` + strings.Repeat(`0\u002c`, 100) + `0]}}`
	stdout, stderr, err := scanBytes(t, "s.json", []byte(`{"resources":[{"manifestJson":"`+js+`"}]}`))
	wantExit1(t, "escaped", err)
	if !strings.Contains(stderr, "resource 1's manifestJson is over 50 values"+asTextOnly) || !strings.Contains(stdout, "document 1, line 1") {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
	noFake(t, "escaped", stdout, stderr)
	// the same as a .pb of readable JSON, its manifest read once, from the parsed snapshot
	stdout, stderr, err = scanBytes(t, "s.pb", []byte(`{"schemaVersion":"`+snapshot.SchemaVersion+`","id":"ghp_abcdefghijklmnopqrstuvwxyz0123456789","resources":[{"manifestJson":"`+js+`"}]}`))
	wantExit1(t, "escaped .pb", err)
	if !strings.Contains(stderr, "resource 1's manifest is over 50 values"+asTextOnly) || !strings.Contains(stdout, "resource 1's manifest, line 1") {
		t.Errorf(".pb: stdout = %q, stderr = %q", stdout, stderr)
	}
	if !strings.Contains(stdout, "the snapshot, outside its manifests  id\n") {
		t.Errorf(".pb: a value outside the manifests has the wrong path: %q", stdout)
	}
}

// check that an inline comment in a manifest too big to parse is still read, whether over textCap or a readable .pb
func TestSnapshotScanBigManifestComments(t *testing.T) {
	lowerCap(t, &textCap, 64)
	lowerCap(t, &docCap, 64)
	body := strings.Repeat("a: 1\n", 20) + "b: 2 # password: Hunter2Hunter2\n"
	for name, body := range map[string]string{"cm.yaml": body, "s.pb": "{\n" + body} {
		stdout, stderr, err := scanBytes(t, name, []byte(body))
		wantExit1(t, name, err)
		if !strings.Contains(stdout, ", a comment") {
			t.Errorf("%s: stdout = %q, stderr = %q", name, stdout, stderr)
		}
		noFake(t, name, stdout, stderr)
	}
}

// check that a comment after a later # is found, and that a line of very many is read without reading the rest of the line for each
func TestSnapshotScanCommentMarks(t *testing.T) {
	underCeiling(t, 256, commentMarks)
}

func commentMarks(t *testing.T) {
	line := `a: "x #y" ` + strings.Repeat("# ", 100_000) + "# password: Hunter2Hunter2 #z"
	// timed by the thread's CPU, so a busy machine doesnt count, invoking cputime.Thread, its defined in internal/cputime
	d := cputime.Thread(func() {
		if hits := commentsOf([]byte(line)); len(hits) == 0 {
			t.Error("the value wasn't found")
		}
		// a plain value under a secret-like name after a second #, only reading from that # tells its key
		if hits := commentsOf([]byte(`a: "x # y" # API_TOKEN: no way`)); len(hits) == 0 {
			t.Error("the value after a later # wasn't found")
		}
	})
	// reading the rest of the line for each would read some 10 billion bytes, minutes of work
	if d > testguard.Within(30*time.Second) {
		t.Errorf("took %s of CPU", d)
	}
}

// check that a protobuf manifest that doesnt parse is read as text, and the manifests after it are still scanned, with the error given
func TestSnapshotScanBrokenManifest(t *testing.T) {
	for name, bad := range map[string]string{
		"not JSON":    `{"data":{"password":"Hunter2Hunter2"`,
		"given twice": `{"data":{"password":"Hunter2Hunter2","password":""}}`,
	} {
		stdout, err := scanFails(t, name, "s.pb", string(protoSnapshot(t,
			&snapshotv1alpha1.Resource{ManifestJson: bad},
			&snapshotv1alpha1.Resource{ManifestJson: `{"kind":"ConfigMap","data":{"API_TOKEN":"Hunter2Hunter2"}}`},
		)))
		if !strings.Contains(stdout, "resource 1's manifest, line 1") || !strings.Contains(stdout, "data.API_TOKEN") || err == nil || !strings.Contains(err.Error(), "resource 1's manifest") {
			t.Errorf("%s: stdout = %q, err = %v", name, stdout, err)
		}
	}
}

// check that a line read as text whose parse would drop a value, a key given twice, still has both read
func TestSnapshotScanTextDuplicateKey(t *testing.T) {
	// invoking textLines, its defined in snapshotscan.go
	for _, line := range []string{`{"password":"Hunter2Hunter2","password":""}`, `x: {"password":"Hunter2Hunter2","password":""}`, `{password: Hunter2Hunter2, password: ''}`} {
		if hits := linesOf([]byte(line)); len(hits) == 0 {
			t.Errorf("%s: nothing found", line)
		}
	}
}

// check that a directory of only a file too big to parse says so, not that scan reads none of it
func TestSnapshotScanOnlyTooBig(t *testing.T) {
	lowerCap(t, &textCap, 8)
	_, _, err := scanBytes(t, "a.txt", []byte("acme shop acme shop\n"))
	if err == nil || !strings.Contains(err.Error(), "was small enough to parse") {
		t.Errorf("err = %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
