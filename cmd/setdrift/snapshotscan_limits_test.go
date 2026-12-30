// tests that every limit inside the detector and the scan that cuts reading is said, never passed over as clean

package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gzBytes gzips s
func gzBytes(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.Bytes()
}

// gz64 gzips s and encodes it as base64
func gz64(s string) string { return base64.StdEncoding.EncodeToString(gzBytes(s)) }

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// limitRows are each limit, a value past it that hides a made-up credential there, one inside it, and what scan says of the first
func limitRows() map[string]struct{ past, within, says string } {
	secret := "password: Hunter2Hunter2\n"
	// words are runs that could be encoded, but decode to nothing readable
	words := func(n int) string { return strings.Repeat("qqqqqqqqqqqqqqqqqqqq ", n) }
	return map[string]struct{ past, within, says string }{
		"gzip":            {gz64(strings.Repeat("acme\n", 1<<18) + secret), gz64("acme shop\n"), "inflates past 1 MiB"},
		"JSON":            {`{"pad":"` + strings.Repeat("a", 4<<20) + `","password":"Hunter2Hunter2"}`, `{"pad":"a","note":"b"}`, "JSON text over 4 MiB"},
		"encoded words":   {words(300) + b64(secret), words(100), "more than 256 encoded words"},
		"base64 twice":    {b64(b64(secret)), b64("acme shop, nothing here"), "encoded more than once"},
		"base64 inside":   {b64("acme shop config\nblob: " + b64(secret)), b64("acme shop\nnote: hello\n"), "encoded more than once"},
		"URL twice":       {url.QueryEscape(url.QueryEscape("a=1&password=Hunter2Hunter2")), url.QueryEscape("a=1&b=c d"), "URL-encoded more than once"},
		"JSON in JSON":    {`{"config":"{\"password\":\"Hunter2Hunter2\"}"}`, `{"config":"{\"note\":\"b\"}"}`, "JSON text inside JSON text"},
		"gzip cut short":  {base64.StdEncoding.EncodeToString(gzBytes(strings.Repeat("acme shop\n", 200) + secret)[:60]), gz64("acme shop\n"), "compressed"},
		"compressed raw":  {"PK\x03\x04 acme shop archive", "PK acme shop archive", "a compressed value"},
		"compressed":      {base64.StdEncoding.EncodeToString([]byte("PK\x03\x04 acme shop archive")), b64("acme shop archive"), "compressed"},
		"pattern matches": {strings.Repeat("Bearer aaaaaaaaaaaaaaaaaaaaaaaa ", 40), strings.Repeat("Bearer aaaaaaaaaaaaaaaaaaaaaaaa ", 8), "more than 32 matches"},
		"URLs in one":     {"redis://u:" + strings.Repeat("a://", 40) + "b@cache", "redis://cache " + strings.Repeat("https://acme.io ", 40), "more than 32 URLs in one value"},
	}
}

// limitFiles are the file as each way of reading takes it, a YAML manifest, a protobuf manifest, a text file and a comment
func limitFiles(t *testing.T, value string) map[string][]byte {
	t.Helper()
	quoted, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	object := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop"},"data":{"blob":` + string(quoted) + `}}`
	return map[string][]byte{
		"cm.json": []byte(object),
		"s.pb":    protoSnapshot(t, &snapshotv1alpha1.Resource{ManifestJson: object}),
	}
}

// check that each limit is said when a value goes past it, and nothing is said when it doesnt
func TestSnapshotScanDetectorLimits(t *testing.T) {
	underCeiling(t, 512, detectorLimits)
}

func detectorLimits(t *testing.T) {
	for name, row := range limitRows() {
		for file, body := range limitFiles(t, row.past) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{file: string(body)})
			stdout, stderr, err := runCmd(t, "snapshot", "scan", "--strict", dir)
			var ee *exitError
			switch {
			case strings.Contains(stdout+stderr, "Hunter2"):
				t.Errorf("%s, %s: a value was printed", name, file)
			case strings.Contains(stderr, "no value looks like a credential"):
				t.Errorf("%s, %s: called clean", name, file)
			case !errors.As(err, &ee) || ee.code != 1:
				t.Errorf("%s, %s: err = %v", name, file, err)
			case !strings.Contains(stderr, row.says):
				t.Errorf("%s, %s: doesnt say %q: %.300s", name, file, row.says, stderr)
			}
		}
		for file, body := range limitFiles(t, row.within) {
			_, stderr, err := scanBytes(t, file, body)
			if strings.Contains(stderr, "not read whole") {
				t.Errorf("%s within, %s: %v %.300s", name, file, err, stderr)
			}
		}
	}
}

// check the limits on where a value sits, a key of many parts, a ConfigMap's compressed binaryData, a long line and a comment
func TestSnapshotScanPlacedLimits(t *testing.T) {
	head := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: shop}\n"
	for name, c := range map[string]struct{ file, body, says string }{
		"key parts":  {"cm.yaml", head + "data:\n  " + strings.Repeat("a.", 40) + "b: acme\n", "a key of more than 32 parts"},
		"binaryData": {"cm.yaml", head + "binaryData:\n  blob: " + gz64("password: Hunter2Hunter2") + "\n", "compressed"},
		"long line":  {"a.txt", strings.Repeat("acme ", 20<<10) + "\n", "a line over 64 KiB"},
		"text line":  {"a.txt", "blob " + b64(b64("password: Hunter2Hunter2\n")) + "\n", "encoded more than once"},
		"comment":    {"cm.yaml", head + "# " + b64(b64("password: Hunter2Hunter2\n")) + "\n", "encoded more than once"},
	} {
		stdout, stderr, err := scanBytes(t, c.file, []byte(c.body))
		if strings.Contains(stdout+stderr, "Hunter2") || strings.Contains(stderr, "no value looks like a credential") || !strings.Contains(stderr, c.says) {
			t.Errorf("%s: %v %.300s", name, err, stderr)
		}
		// named on its own its an error, as for any part not read
		dir := t.TempDir()
		writeFiles(t, dir, map[string]string{c.file: c.body})
		if _, _, err := runCmd(t, "snapshot", "scan", dir+"/"+c.file); err == nil {
			t.Errorf("%s named: no error", name)
		}
	}
}

// check that a limit is said wherever the value sits, a window of a long line, a value outside a snapshot's manifests, an anchor name and a value outside any object
func TestSnapshotScanUnreadPlaces(t *testing.T) {
	twice := b64(b64("password: Hunter2Hunter2\n"))
	word := strings.TrimRight(twice, "=")
	outside, err := proto.Marshal(&snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Id: twice})
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		file string
		body []byte
	}{
		"window":    {"a.txt", []byte(strings.Repeat("acme ", 20<<10) + twice + "\n")},
		"outside":   {"s.pb", outside},
		"anchor":    {"cm.yaml", []byte("kind: ConfigMap\ndata: {x: &" + word + " acme}\n")},
		"no object": {"rest.yaml", []byte("- " + twice + "\n")},
	} {
		stdout, stderr, _ := scanBytes(t, c.file, c.body)
		if !strings.Contains(stderr, "encoded more than once") || strings.Contains(stdout+stderr, "Hunter2") {
			t.Errorf("%s: stderr = %.300s", name, stderr)
		}
	}
}

// check that what one file left unread isnt said of the next, and a file read again as lines after it doesnt parse counts each value once
func TestSnapshotScanOneFileAtATime(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.txt": strings.Repeat("acme ", 20<<10) + "\n", "z.txt": "acme\n"})
	if _, stderr, _ := runCmd(t, "snapshot", "scan", dir); !strings.Contains(stderr, "a.txt (holds") || strings.Contains(stderr, "z.txt") {
		t.Errorf("stderr = %.300s", stderr)
	}
	stdout, stderr, _ := scanBytes(t, "bad.yaml", []byte("kind: ConfigMap\ndata: {password: Hunter2Hunter2}\n---\na: [\n"))
	if !strings.Contains(stderr, "1 value looks like") || strings.Count(stdout, "  read as text\n") != 1 {
		t.Errorf("stdout = %q, stderr = %q", stdout, stderr)
	}
}

// check that the list of hits stops at maxHits and says how many more there are, in every way of reading, and that no value is printed
func TestSnapshotScanHitsCapped(t *testing.T) {
	lowerCap(t, &maxHits, 3)
	var data, lines, comments strings.Builder
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j"} {
		data.WriteString("  " + k + "_password: Hunter2Hunter2\n")
		lines.WriteString(k + "_password: Hunter2Hunter2\n")
		comments.WriteString("# " + k + "_password: Hunter2Hunter2\n")
	}
	for name, body := range map[string]string{
		"cm.yaml":  "kind: ConfigMap\ndata:\n" + data.String(),
		"a.txt":    lines.String(),
		"c.yaml":   "a: 1\n" + comments.String(),
		"bad.yaml": "a: [\n" + lines.String(),
	} {
		stdout, stderr, err := scanBytes(t, name, []byte(body))
		if strings.Count(stdout, "  read as text\n")+strings.Count(stdout, "data.") > 3 || !strings.Contains(stdout, "7 more not listed") || !strings.Contains(stderr, "10 values look like credentials") {
			t.Errorf("%s: stdout = %q, stderr = %q", name, stdout, stderr)
		}
		if err == nil || strings.Contains(stdout+stderr, "Hunter2") {
			t.Errorf("%s: err = %v, or a value was printed", name, err)
		}
	}
	// nothing is said when the list holds every hit
	if stdout, _, _ := scanBytes(t, "few.txt", []byte("a_password: Hunter2Hunter2\n")); strings.Contains(stdout, "not listed") {
		t.Errorf("under the cap: %q", stdout)
	}
	// the cap is for the run, not each file
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.txt": lines.String(), "b.txt": lines.String()})
	stdout, _, _ := runCmd(t, "snapshot", "scan", dir)
	// a file with every hit past the cap is still named as having one
	if !strings.Contains(stdout, "17 more not listed") || !strings.Contains(stdout, "b.txt") || strings.Contains(stdout, "Hunter2") {
		t.Errorf("two files: %q", stdout)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
