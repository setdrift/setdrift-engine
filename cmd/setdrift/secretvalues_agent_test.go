// tests that no secret value survives the agent's output, what it sends to ingest, the files it writes to a directory or bucket and what diff prints from them

package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/agent"
	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// runAgentToDir takes a directory of manifests and an output directory, runs the agent's capture, seal, sign and send once, and gives back the files it wrote and its log
// the log is an output too, so its kept at debug level for the leak check
func runAgentToDir(t *testing.T, in, out string) ([]string, string) {
	t.Helper()
	buf := &agent.Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	buf.Log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a := &agent.Agent{
		Capturer: &agent.Capturer{Collector: collect.FileSource{Dir: in}, ClusterName: "leak", Version: "test"},
		Store:    &agent.MemoryStore{}, Buffer: buf, Dest: agent.DirDestination{Dir: out},
		Settle: time.Minute, Interval: 15 * time.Minute, Version: "test", Log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	ctx := context.Background()
	if err := a.Init(ctx); err != nil {
		t.Fatal(err)
	}
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	files, _ := filepath.Glob(filepath.Join(out, "*"))
	// checking a snapshot and its .sig were written, a capture that failed would pass the check with nothing to check
	if len(files) != 2 {
		t.Fatalf("the agent wrote %v, want a .pb.zst and its .sig", files)
	}
	// checking the log has lines, an empty one would pass the check with nothing to check
	if !strings.Contains(logs.String(), "snapshot") {
		t.Fatalf("the agent logged no snapshot:\n%s", logs.String())
	}
	return files, logs.String()
}

// agentText takes a file the agent wrote and gives back its text, decompressed, since zstd would hide a value from a plain search
func agentText(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //#nosec G304 -- a file the test's own agent wrote
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.IsCompressed(b) {
		if b, err = snapshot.Decompress(b); err != nil {
			t.Fatal(err)
		}
	}
	return string(b)
}

// check that no secret value survives the agent's files, the same bytes it sends to a bucket or ingest, or what diff and snapshot json print from them
func TestNoSecretValueSurvivesAgent(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	forms := writeSecretFixture(t, in)
	files, log := runAgentToDir(t, in, out)
	checkSecretForms(t, forms, "the agent's log", log)
	for _, f := range files {
		checkSecretForms(t, forms, f, agentText(t, f))
	}
	snap := files[0]
	if !strings.HasSuffix(snap, ".pb.zst") {
		snap = files[1]
	}
	stdout, stderr, err := runCmd(t, "snapshot", "json", snap)
	if err != nil {
		t.Fatalf("snapshot json: %v\n%s", err, stderr)
	}
	checkSecretForms(t, forms, "snapshot json of the agent's file", stdout+stderr)
	stdout, stderr, _ = runCmd(t, "diff", snap, in)
	checkSecretForms(t, forms, "diff of the agent's file", stdout+stderr)
}

// check that no secret value survives what the agent sends to ingest, the snapshot body, its headers and the health report
func TestNoSecretValueSurvivesAgentWire(t *testing.T) {
	in := t.TempDir()
	forms := writeSecretFixture(t, in)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	store := &agent.MemoryStore{}
	buf := &agent.Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	// the log is an output too, kept at debug level for the leak check
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	buf.Log = log
	a := &agent.Agent{
		Capturer: &agent.Capturer{Collector: collect.FileSource{Dir: in}, ClusterName: "leak", Version: "test"},
		Store:    store, Buffer: buf, Settle: time.Minute, Interval: 15 * time.Minute, Version: "test", Log: log,
		Dest: &agent.Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: store, Version: "test", Log: log,
			Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }},
	}
	ctx := context.Background()
	if err := a.Init(ctx); err != nil {
		t.Fatal(err)
	}
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	if _, err := a.Dest.(agent.HealthReporter).ReportHealth(ctx, a.Health()); err != nil {
		t.Fatal(err)
	}
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if len(fake.Snapshots) != 1 || len(fake.Health) != 1 {
		t.Fatalf("ingest got %d snapshots and %d health reports, want 1 and 1 (last error %q)", len(fake.Snapshots), len(fake.Health), a.Health().LastError)
	}
	r := fake.Snapshots[0]
	checkSecretForms(t, forms, "the snapshot sent to ingest", string(r.Body))
	checkSecretForms(t, forms, "the snapshot's headers", r.ID+r.Signature+r.ContentType+r.Encoding)
	h, _ := json.Marshal(fake.Health[0])
	checkSecretForms(t, forms, "the health report", string(h))
	// the log holds no secret value and not the enrollment token, and has lines, an empty one would check nothing
	if !strings.Contains(logs.String(), "enrolled") {
		t.Fatalf("the agent logged no enrollment:\n%s", logs.String())
	}
	checkSecretForms(t, append(forms, "acme-token"), "the agent's log", logs.String())
}

// check the check, a secret value planted where redaction doesnt look, a word in a ConfigMap's prose, a whole value of its length reads as a token and is hidden, is found in the agent's compressed output
// without this, a check that couldnt see into the zstd files would pass whatever they held
func TestSecretCheckSeesAgentLeak(t *testing.T) {
	in, out := t.TempDir(), t.TempDir()
	forms := writeSecretFixture(t, in)
	leak := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: leak, namespace: shop}\ndata: {pasted: see " + secretValues[0] + " docs}\n"
	if err := os.WriteFile(filepath.Join(in, "leak.yaml"), []byte(leak), 0o600); err != nil {
		t.Fatal(err)
	}
	files, _ := runAgentToDir(t, in, out)
	found := false
	for _, f := range files {
		if strings.HasSuffix(f, ".pb.zst") {
			found = checkSecretFormsQuiet(forms, agentText(t, f)) || found
		}
	}
	if !found {
		t.Fatal("a secret value planted in a ConfigMap was not found in the agent's output: the check cant see into it")
	}
}

// checkSecretFormsQuiet tells if any form is in the text, without failing a test
func checkSecretFormsQuiet(forms []string, text string) bool {
	for _, f := range forms {
		if strings.Contains(text, f) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
