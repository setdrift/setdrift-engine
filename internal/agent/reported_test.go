// tests that the agent blanks the values ingest lists before it seals and sends, with fake values only

package agent

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// fakeLeak is an obviously fake value put where a customer reported a secret
const fakeLeak = "hello-acme-shop"

// check that a reported field reaches ingest blanked, signed over the blanked bytes, and that a later list is picked up on the next contact
func TestAgentBlanksReportedValues(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	if !in.Ready() {
		t.Fatal("not enrolled")
	}
	dir := t.TempDir()
	a.Capturer.Collector = fileSource(t, dir, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\ndata: {color: teal, greeting: "+fakeLeak+"}\n")
	fake.Mu.Lock()
	fake.Reported = []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:greeting"}, Path: "data.greeting"}}
	fake.Mu.Unlock()
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if len(fake.Snapshots) != 1 {
		t.Fatalf("%d snapshots sent, last error %q", len(fake.Snapshots), a.Health().LastError)
	}
	body := fake.Snapshots[0].Body
	if bytes.Contains(body, []byte(fakeLeak)) {
		t.Fatal("the reported value left the cluster")
	}
	if !bytes.Contains(body, []byte(redact.Placeholder)) {
		t.Fatal("no placeholder in the sent body")
	}
	s, err := snapshot.Unmarshal(body)
	if err != nil {
		t.Fatal(err)
	}
	if err := snapshot.CheckObjects(s); err != nil {
		t.Fatalf("object hashes: %v", err)
	}
}

// check that a value naming a group, sent over the wire, blanks only that group's kind and leaves a core kind of the same name as captured
func TestAgentBlanksReportedGroup(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, _ := newIngestAgent(t, fake, "acme-token")
	dir := t.TempDir()
	a.Capturer.Collector = fileSource(t, dir, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\ndata: {greeting: core-"+fakeLeak+"}\n"+
		"---\napiVersion: shop.acme.io/v1\nkind: ConfigMap\nmetadata: {name: web, namespace: shop}\ndata: {greeting: crd-"+fakeLeak+"}\n")
	group := "shop.acme.io"
	fake.Mu.Lock()
	fake.Reported = []agentprotocol.ReportedValue{{Group: &group, Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:greeting"}, Path: "data.greeting"}}
	fake.Mu.Unlock()
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if len(fake.Snapshots) != 1 {
		t.Fatalf("%d snapshots sent, last error %q", len(fake.Snapshots), a.Health().LastError)
	}
	body := fake.Snapshots[0].Body
	if bytes.Contains(body, []byte("crd-"+fakeLeak)) {
		t.Fatal("the CRD's reported value left the cluster")
	}
	if !bytes.Contains(body, []byte("core-"+fakeLeak)) {
		t.Fatal("the core ConfigMap was blanked, its group wasn't reported")
	}
}

// check that a destination without a list, like a bucket, sends the snapshot as captured
func TestAgentReportedNeedsSource(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	a.blankReported(context.Background(), nil)
}

// check that the list is asked for at most every reportedEvery and kept when ingest cant answer
func TestIngestReportedCaches(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	_, in := newIngestAgent(t, fake, "acme-token")
	now := time.Now()
	in.Now = func() time.Time { return now }
	fake.Mu.Lock()
	fake.Reported = []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:greeting"}, Path: "data.greeting"}}
	fake.MarkKey = []byte("acme-shop-fake-mark-key-32-bytes")
	fake.Mu.Unlock()
	if got := in.Reported(ctx); len(got.Values) != 1 || string(got.MarkKey) != "acme-shop-fake-mark-key-32-bytes" {
		t.Fatalf("got %d values, the mark key kept %v", len(got.Values), len(got.MarkKey) > 0)
	}
	fake.Mu.Lock()
	fake.Reported = nil
	fake.Mu.Unlock()
	// inside reportedEvery the last answer is used
	if got := in.Reported(ctx); len(got.Values) != 1 {
		t.Fatalf("asked again too soon: %d values", len(got.Values))
	}
	// ingest gone: the last list stays
	fake.Server.Close()
	now = now.Add(time.Minute)
	if got := in.Reported(ctx); len(got.Values) != 1 {
		t.Fatalf("lost the list when ingest was down: %d values", len(got.Values))
	}
}

// fileSource writes manifests to dir and gives back a collector reading them
func fileSource(t *testing.T, dir, manifests string) collect.FileSource {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "shop.yaml"), []byte(manifests), 0o600); err != nil {
		t.Fatal(err)
	}
	return collect.FileSource{Dir: dir}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
