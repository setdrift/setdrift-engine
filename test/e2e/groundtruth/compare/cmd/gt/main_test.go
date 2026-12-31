package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSecret stands for a value a cluster, kubectl or a file could hold, gt may print it nowhere
const fakeSecret = "FAKEVALUE-sd-gt-7f3a"

// goodCase is a source-only case that loads, for judging a fact with
const goodCase = `id: k8s/kind-served
phase: "1"
covers: [k8s.kind]
probe: kind-served
meaning: source-only
source: {cloud: aws, cluster: fixture, manifest: source.yaml, object: service/shop}
reads: {source: [service]}
expect:
  source: {served: "true"}
  evidence: ["kubernetes/kubernetes@v1.33.0 staging/src/k8s.io/kubectl/pkg/cmd/apply/apply.go:1"]
`

// check gt prints no outside text on stdout, stderr or the results file, a fake value fed through a fact's error, its dry-run output and an overlay
func TestRunPrintsNoOutsideText(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("cases/k8s/kind-served/case.yaml", goodCase)
	write("cases/k8s/kind-served/source.yaml", "apiVersion: v1\nkind: Service\nmetadata:\n  name: shop\n")
	results := filepath.Join(dir, "results.jsonl")
	errored := write("errored.json", `{"case":"k8s/kind-served","side":"source","cloud":"aws","probe":"kind-served","raw":{},"error":"kubectl said password=`+fakeSecret+`"}`)
	dryRun := write("dryrun.json", `{"case":"k8s/kind-served","side":"source","cloud":"aws","probe":"kind-served","raw":{"discovery":[{"apiVersion":"v1","kind":"Service","served":true}],"dry_run_exit":1,"dry_run_output":"data.password: `+fakeSecret+`"}}`)
	notJSON := write("bad.json", `{"error": "`+fakeSecret)
	for name, tc := range map[string]struct {
		args  []string
		stdin string
	}{
		"a fact's error":        {args: []string{"judge", "--cases", filepath.Join(dir, "cases"), "--run", "abcd1234", "--case", "k8s/kind-served", "--source", errored, "--out", results}},
		"a fact's dry-run":      {args: []string{"judge", "--cases", filepath.Join(dir, "cases"), "--run", "abcd1234", "--case", "k8s/kind-served", "--source", dryRun, "--out", results}},
		"a fact that isnt JSON": {args: []string{"judge", "--cases", filepath.Join(dir, "cases"), "--run", "abcd1234", "--case", "k8s/kind-served", "--source", notJSON, "--out", results}},
		"a bad overlay":         {args: []string{"renamespace", "--from", "sd-gt-abcd1234-a", "--to", "sd-gt-abcd1234-b", "--run", "abcd1234"}, stdin: "kind: Service\nmetadata:\n  name: !!int " + fakeSecret + "\n"},
		"an overlay's name":     {args: []string{"renamespace", "--from", "sd-gt-abcd1234-a", "--to", "sd-gt-abcd1234-b", "--run", "abcd1234"}, stdin: "kind: Service\nmetadata:\n  name: shop " + fakeSecret + "\n"},
		"a bad record":          {args: []string{"sweep-select", "--cloud", "aws", "--run", "abcd1234", "--record", write("record", "uid "+fakeSecret+" x\n")}, stdin: "{}"},
		"a bad listing":         {args: []string{"sweep-select", "--cloud", "aws", "--run", "abcd1234"}, stdin: `{"ResourceTagMappingList": "` + fakeSecret + `"}`},
	} {
		var stdout, stderr bytes.Buffer
		rc := run(tc.args, strings.NewReader(tc.stdin), &stdout, &stderr)
		if rc == 0 && !strings.HasPrefix(stdout.String(), "fail") {
			t.Errorf("%s passed, so the test proves nothing: %s", name, stdout.String())
		}
		if strings.Contains(stdout.String()+stderr.String(), fakeSecret) {
			t.Errorf("%s printed the fake value:\n%s%s", name, stdout.String(), stderr.String())
		}
	}
	b, err := os.ReadFile(results)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) == 0 || bytes.Contains(b, []byte(fakeSecret)) {
		t.Errorf("the results file is empty or holds the fake value:\n%s", b)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
