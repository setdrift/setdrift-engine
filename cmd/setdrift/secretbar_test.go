// measures the redactor against the fixed secret corpus in testdata/corpus/secret-bar, the v0.7.0 release bar
// every case goes through export, the snapshot JSON it writes, error text and the agent's capture, and each secret kept or ordinary value redacted is counted
// the counts must match testdata/corpus/secret-bar/baseline.json, SECRETBAR_UPDATE=1 rewrites it, and CI fails a pull request whose baseline is worse than main's

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"google.golang.org/protobuf/encoding/protojson"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/yaml"

	"setdrift.io/setdrift-engine/internal/agent"
	"setdrift.io/setdrift-engine/internal/leakfixture"
	"setdrift.io/setdrift-engine/internal/secretbar"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// secretBarDir is the corpus
const secretBarDir = "../../testdata/corpus/secret-bar"

// check that the redactor does on the corpus exactly what baseline.json says, no secret kept and no value redacted that it doesnt list
// a case it does worse on fails, a case it does better on fails too until the baseline is rewritten, so the better result is kept
// the output names cases and counts, never a value
func TestSecretBar(t *testing.T) {
	cases, err := secretbar.Load(secretBarDir)
	if err != nil {
		t.Fatal(err)
	}
	got := measureSecretBar(t, cases)
	t.Logf("results by where each case sits\n%s", got.Table(cases))
	if report := os.Getenv("SECRETBAR_REPORT"); report != "" {
		if err := got.Write(report); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(secretBarDir, "baseline.json")
	if os.Getenv("SECRETBAR_UPDATE") != "" {
		if err := got.Write(path); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := secretbar.Read(path)
	if err != nil {
		t.Fatalf("%v, run SECRETBAR_UPDATE=1 go test ./cmd/setdrift -run TestSecretBar to write it", err)
	}
	ch := secretbar.Compare(want, got)
	for _, w := range ch.Worse {
		t.Errorf("worse than the baseline: %s", w)
	}
	if len(ch.Better)+len(ch.Added)+len(ch.Removed) > 0 {
		t.Errorf("the baseline is out of date, %d results better, %d cases added, %d taken out, run SECRETBAR_UPDATE=1 go test ./cmd/setdrift -run TestSecretBar and commit baseline.json",
			len(ch.Better), len(ch.Added), len(ch.Removed))
		for _, b := range ch.Better {
			t.Log(b)
		}
	}
}

// measureSecretBar runs every case through each path and gives back what each missed and flagged
func measureSecretBar(t *testing.T, cases []secretbar.Case) *secretbar.Results {
	t.Helper()
	setClock(t, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	res := secretbar.NewResults(cases)
	in, out := t.TempDir(), t.TempDir()
	// invoking writeSecretBar to write the case objects, its defined below
	writeSecretBar(t, cases, in)

	// invoking measureSecretExport for the export and snapshot paths, its defined below
	measureSecretExport(t, cases, res, in, out, func(args ...string) (string, string, error) { return runCmd(t, args...) })

	// the agent's capture, read from the same files, as protobuf JSON, each manifest a string as uplink sends it
	capturer := &agent.Capturer{Collector: collect.FileSource{Dir: in}, ClusterName: "bar", Version: "v0.7.0-test"}
	s, err := capturer.Capture(context.Background(), time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("capture: %s", redact.Scrub(err))
	}
	b, err := protojson.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	judgeSnapshot(t, res.Paths["agent"], cases, b)

	// error text
	for i, c := range cases {
		judgeError(res.Paths["errtext"], c, i)
	}
	res.Sort()
	return res
}

// check what a released setdrift binary, SECRETBAR_BIN its absolute path, keeps and flags on the corpus, so two releases can be compared
// only export and the snapshot it writes can be run from a binary, error text and the agent's capture cant
func TestSecretBarRelease(t *testing.T) {
	bin := os.Getenv("SECRETBAR_BIN")
	if bin == "" {
		t.Skip("set SECRETBAR_BIN to a released setdrift binary")
	}
	cases, err := secretbar.Load(secretBarDir)
	if err != nil {
		t.Fatal(err)
	}
	res := secretbar.NewResults(cases)
	in, out := t.TempDir(), t.TempDir()
	writeSecretBar(t, cases, in)
	measureSecretExport(t, cases, res, in, out, func(args ...string) (string, string, error) {
		var stdout, stderr strings.Builder
		cmd := exec.Command(bin, args...) // #nosec G204 -- the binary the person running the test named
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		return stdout.String(), stderr.String(), err
	})
	res.Sort()
	// writing the case by case results when asked, to compare two releases
	if report := os.Getenv("SECRETBAR_REPORT"); report != "" {
		if err := res.Write(report); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"export", "snapshot"} {
		caught := 0
		for _, c := range cases {
			if c.Secret && c.Where != "errtext" && !slices.Contains(res.Paths[path].Missed, c.ID) {
				caught++
			}
		}
		t.Logf("%s: %d secrets caught, %d missed, %d false positives", path, caught, len(res.Paths[path].Missed), len(res.Paths[path].Flagged))
	}
}

// writeSecretBar writes each case's object to its own file in dir, checking each secret is in it to begin with
func writeSecretBar(t *testing.T, cases []secretbar.Case, in string) {
	t.Helper()
	ns := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: " + secretbar.Namespace + "\n"
	if err := os.WriteFile(filepath.Join(in, "0000-namespace.yaml"), []byte(ns), 0o600); err != nil {
		t.Fatal(err)
	}
	// writing each case's object to its own file, and checking each secret is in it to begin with
	for i, c := range cases {
		o := c.Object(i)
		if o == nil {
			continue
		}
		b, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if n := heldValues(string(b), c.Values); n != len(c.Values) {
			t.Fatalf("%s: its object holds %d of its %d values before redaction, the case is broken", c.ID, n, len(c.Values))
		}
		if err := os.WriteFile(filepath.Join(in, c.ObjectName(i)+".yaml"), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// measureSecretExport exports the case objects in dir in with run and judges the files and the snapshot JSON written to out
func measureSecretExport(t *testing.T, cases []secretbar.Case, res *secretbar.Results, in, out string, run func(args ...string) (string, string, error)) {
	t.Helper()
	// export, the files it writes outside snapshots and what it prints
	stdout, stderr, err := run("export", "--from-dir", in, "--cluster-name", "bar", "-o", out)
	if err != nil {
		t.Fatalf("export: %s", redact.Scrub(err))
	}
	files := map[string]string{}
	shared := stdout + stderr
	var snapshotJSON []byte
	err = filepath.WalkDir(out, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p) // #nosec G304 -- a file the test's own export wrote
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(out, p)
		switch {
		case strings.HasPrefix(rel, "snapshots/"):
			if strings.HasSuffix(rel, ".json") {
				snapshotJSON = b
			}
		// an object with a redaction is written under redacted/ as .yaml.redacted, outside the applied set
		case (strings.HasSuffix(rel, ".yaml") || strings.HasSuffix(rel, ".yaml.redacted")) && strings.HasPrefix(filepath.Base(rel), "sb"):
			files[strings.TrimSuffix(strings.TrimSuffix(filepath.Base(rel), ".redacted"), ".yaml")] = string(b)
		default:
			shared += "\n" + string(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	judge(res.Paths["export"], cases, shared, func(name string) (string, map[string]any) {
		text, ok := files[name]
		if !ok {
			return "", nil
		}
		var o map[string]any
		if yaml.Unmarshal([]byte(text), &o) != nil {
			return text, nil
		}
		return text, o
	})

	// the snapshot JSON export wrote
	if snapshotJSON == nil {
		t.Fatal("export wrote no snapshot JSON")
	}
	judgeSnapshot(t, res.Paths["snapshot"], cases, snapshotJSON)
}

// judge records what a path did to each case with an object, given the text all objects share and a function giving each object's text and decoded form
// a secret is missed when its object's text or the shared text holds it, plain or encoded
// a value that isnt a secret is flagged when its object is there and the value is changed in its place, or gone with a placeholder in the object
func judge(p *secretbar.Path, cases []secretbar.Case, shared string, object func(name string) (string, map[string]any)) {
	var all []string
	for _, c := range cases {
		all = append(all, c.Values...)
	}
	inShared := map[string]bool{}
	sharedLayers := textLayers(shared)
	for _, v := range all {
		if heldIn(sharedLayers, []string{v}) > 0 {
			inShared[v] = true
		}
	}
	for i, c := range cases {
		if c.Where == "errtext" {
			continue
		}
		text, o := object(c.ObjectName(i))
		if c.Secret {
			missed := heldValues(text, c.Values) > 0
			for _, v := range c.Values {
				missed = missed || inShared[v]
			}
			if missed {
				p.Missed = append(p.Missed, c.ID)
			}
			continue
		}
		if o == nil {
			continue
		}
		// a value thats gone counts only when the object holds a placeholder, export drops tool markers like Helm's managed-by label and managedFields as it always has
		if v, ok := c.Field(o); ok && v != c.Text || !ok && strings.Contains(text, redact.Placeholder) {
			p.Flagged = append(p.Flagged, c.ID)
		}
	}
}

// judgeSnapshot judges a snapshot as JSON, each resource's manifest as its object and the rest of the snapshot as shared text
func judgeSnapshot(t *testing.T, p *secretbar.Path, cases []secretbar.Case, b []byte) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	objects := map[string]map[string]any{}
	texts := map[string]string{}
	resources, _ := doc["resources"].([]any)
	var rest []any
	for _, r := range resources {
		m, _ := r.(map[string]any)
		name, _ := m["name"].(string)
		if !strings.HasPrefix(name, "sb") {
			rest = append(rest, r)
			continue
		}
		rb, _ := json.Marshal(m)
		texts[name] = string(rb)
		// the manifest is an object, or a string of JSON in a snapshot that writes it so
		switch man := m["manifest"].(type) {
		case map[string]any:
			objects[name] = man
		case string:
			var o map[string]any
			if json.Unmarshal([]byte(man), &o) == nil {
				objects[name] = o
			}
		}
		if mj, ok := m["manifestJson"].(string); ok {
			var o map[string]any
			if json.Unmarshal([]byte(mj), &o) == nil {
				objects[name] = o
			}
		}
	}
	doc["resources"] = rest
	sb, _ := json.Marshal(doc)
	judge(p, cases, string(sb), func(name string) (string, map[string]any) { return texts[name], objects[name] })
}

// heldValues counts the values text holds, plain or under base64 and gzip as leakfixture.Holds finds them, or as UTF-16, in the text or the text URL-decoded
func heldValues(text string, values []string) int {
	return heldIn(textLayers(text), values)
}

// textLayers gives back every layer of text and of text URL-decoded, by leakfixture.Layers
func textLayers(text string) []string {
	l := leakfixture.Layers(text)
	if u, err := url.QueryUnescape(text); err == nil && u != text {
		l = append(l, leakfixture.Layers(u)...)
	}
	return l
}

// heldIn counts the values found in any of the layers, as they are or as UTF-16
func heldIn(layers []string, values []string) int {
	n := 0
	for _, v := range values {
		wide := make([]byte, 0, 2*len(v))
		for _, u := range utf16.Encode([]rune(v)) {
			wide = append(wide, byte(u), byte(u>>8))
		}
		for _, l := range layers {
			if strings.Contains(l, v) || strings.Contains(l, string(wide)) {
				n++
				break
			}
		}
	}
	return n
}

// errorField is the field path an API server names for where a case sits
var errorField = map[string]string{
	"configmap": "data", "embedded": "data", "env": "spec.template.spec.containers[0].env[0].value", "args": "spec.template.spec.containers[0].args",
	"annotation": "metadata.annotations", "label": "metadata.labels", "crd": "spec",
}

// judgeError puts the case's value in the error text an API server or a webhook would give and records what the error paths did with it
// a secret is missed when Message, Scrub or ErrorText keeps it, a value that isnt one is flagged when Message, the layer for text from outside, doesnt keep it
func judgeError(p *secretbar.Path, c secretbar.Case, i int) {
	msg, kept := c.Text, c.Text
	if c.Where != "errtext" {
		kept = strconv.Quote(c.Text)
		msg = fmt.Sprintf(`admission webhook "validate.acme.io" denied the request: %s %q: %s[%s]: Invalid value: %s`, c.Where, c.ObjectName(i), errorField[c.Where], c.Name, kept)
	}
	invalid := apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, c.ObjectName(i),
		field.ErrorList{field.Invalid(field.NewPath("spec"), c.Text, "denied by validate.acme.io")})
	outs := []string{
		redact.Message(msg),
		redact.Scrub(errors.New(msg)),
		redact.Scrub(fmt.Errorf("apply shop/%s: %w", c.ObjectName(i), invalid)),
		redact.ErrorText(invalid),
	}
	if c.Secret {
		for _, o := range outs {
			if heldValues(o, c.Values) > 0 {
				p.Missed = append(p.Missed, c.ID)
				return
			}
		}
		return
	}
	if !strings.Contains(outs[0], kept) {
		p.Flagged = append(p.Flagged, c.ID)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
