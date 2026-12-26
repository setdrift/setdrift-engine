// tests that setdrift snapshot json prints a protobuf snapshot as json, and refuses a file that isnt one
// decoding and the json format itself are tested in pkg/snapshot

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// check that snapshot json on an exported .pb prints what --snapshot-json writes for the same export, valid json with each manifest inlined as an object
func TestSnapshotJSON(t *testing.T) {
	dir := t.TempDir()
	pb, js := filepath.Join(dir, "snap.pb"), filepath.Join(dir, "snap.json")
	// exporting the corpus once, writing the snapshot as both .pb and json
	root := newRootCmd()
	root.SetArgs([]string{"export", "--from-dir", corpusInput,
		"-o", filepath.Join(dir, "out"), "--snapshot", pb, "--snapshot-json", js})
	root.SetOut(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	// running snapshot json on the .pb the export wrote
	var out bytes.Buffer
	root = newRootCmd()
	root.SetArgs([]string{"snapshot", "json", pb})
	root.SetOut(&out)
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(js)
	if err != nil {
		t.Fatal(err)
	}
	// checking if the output matches the json the export wrote byte for byte
	if !bytes.Equal(out.Bytes(), want) {
		t.Error("snapshot json output differs from --snapshot-json")
	}
	// the part of the json the test reads, each resource's manifest
	var doc struct {
		Resources []struct {
			Manifest json.RawMessage `json:"manifest"`
		} `json:"resources"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("not valid JSON: %v", err)
	}
	if len(doc.Resources) == 0 {
		t.Fatal("no resources")
	}
	// checking that each manifest is inlined as a json object, not a string
	for i, r := range doc.Resources {
		if !bytes.HasPrefix(bytes.TrimSpace(r.Manifest), []byte("{")) {
			t.Errorf("resource %d: manifest is not an object: %.40s", i, r.Manifest)
		}
	}
}

// check that a file that isnt a snapshot fails with a message saying so
func TestSnapshotJSONRejectsOtherFiles(t *testing.T) {
	dir := t.TempDir()
	// trying an empty file and a yaml file, neither is a snapshot
	for name, content := range map[string]string{"empty": "", "text": "apiVersion: v1\nkind: ConfigMap\n"} {
		f := filepath.Join(dir, name)
		if err := os.WriteFile(f, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		root := newRootCmd()
		root.SetArgs([]string{"snapshot", "json", f})
		root.SetOut(&bytes.Buffer{})
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "not a snapshot") {
			t.Errorf("%s: got error %v, want one saying not a snapshot", name, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
