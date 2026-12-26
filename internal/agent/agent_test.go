// tests the agent's capture, seal, sign, buffer and send path end to end against a directory of acme/shop manifests

package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// shopManifests are the acme/shop objects the tests capture
const shopManifests = `apiVersion: v1
kind: Namespace
metadata: {name: shop}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: web, namespace: shop}
data: {color: teal}
`

// fakeDest records what it was sent and answers with outcome
type fakeDest struct {
	outcome Outcome
	err     error
	got     []Entry
}

func (f *fakeDest) Name() string { return "fake" }

func (f *fakeDest) Send(_ context.Context, e Entry) (Outcome, error) {
	f.got = append(f.got, e)
	return f.outcome, f.err
}

// newTestAgent takes a destination and gives back an agent reading a directory of acme/shop manifests, with the directory
func newTestAgent(t *testing.T, dest Destination) (*Agent, string) {
	t.Helper()
	in := t.TempDir()
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(shopManifests), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := &Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	a := &Agent{
		Capturer: &Capturer{Collector: collect.FileSource{Dir: in}, ClusterName: "acme", Version: "v0.5.0-test"},
		Store:    &MemoryStore{}, Buffer: buf, Dest: dest, Settle: time.Minute, Interval: 15 * time.Minute,
		Version: "v0.5.0-test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if err := a.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, in
}

// check that two snapshots to a directory are signed, chained and read back, and an unchanged cluster after a watch event sends nothing
func TestAgentDirChain(t *testing.T) {
	out := t.TempDir()
	a, in := newTestAgent(t, DirDestination{Dir: out})
	ctx := context.Background()
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	// a watch event with nothing changed is skipped
	a.Snapshot(ctx, false)
	if n, _, _ := a.Buffer.Stats(); n != 0 {
		t.Fatalf("an unchanged snapshot was buffered")
	}
	if err := os.WriteFile(filepath.Join(in, "shop.yaml"), []byte(shopManifests[:len(shopManifests)-6]+"green}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Snapshot(ctx, false)
	a.Drain(ctx)
	files, _ := filepath.Glob(filepath.Join(out, "*.pb.zst"))
	if len(files) != 2 {
		t.Fatalf("%d snapshot files, want 2", len(files))
	}
	var prevHash string
	for i, f := range files {
		raw, _ := os.ReadFile(f)
		sigFile, err := os.ReadFile(f + ".sig")
		if err != nil {
			t.Fatal(err)
		}
		sig, _ := snapshot.ParseSig(sigFile)
		body, err := snapshot.Decompress(raw)
		if err != nil {
			t.Fatal(err)
		}
		if err := sig.Verify(body); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		s, err := snapshot.Unmarshal(body)
		if err != nil {
			t.Fatal(err)
		}
		// the files are named by UUIDv7, so they sort in capture order
		if s.GetSequence() != uint64(i+1) || s.GetPreviousSnapshotSha256() != prevHash || s.GetSchemaVersion() != snapshot.SchemaVersionV1alpha2 {
			t.Fatalf("snapshot %d: sequence %d, previous %q, want previous %q", i, s.GetSequence(), s.GetPreviousSnapshotSha256(), prevHash)
		}
		if s.GetProducer().GetName() != ProducerName || filepath.Base(f) != s.GetId()+".pb.zst" {
			t.Fatalf("producer %v, file %s, id %s", s.GetProducer(), f, s.GetId())
		}
		prevHash = snapshot.SHA256(body)
	}
	if h := a.Health(); h.BufferSnapshots != 0 || h.LastSendAt == "" || h.LastSnapshotAt == "" || h.Topology != "single" {
		t.Fatalf("health %+v", h)
	}
}

// check that a destination asking to retry keeps the snapshot buffered and backs off, and one refusing for good drops it and counts it
func TestAgentRetryAndDrop(t *testing.T) {
	d := &fakeDest{outcome: Retry, err: errors.New("ingest down")}
	a, _ := newTestAgent(t, d)
	ctx := context.Background()
	now := time.Unix(1765900000, 0)
	a.Now = func() time.Time { return now }
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	a.Drain(ctx) // within the backoff, so not tried again
	if len(d.got) != 1 {
		t.Fatalf("sent %d times, want 1 inside the backoff", len(d.got))
	}
	if h := a.Health(); h.BufferSnapshots != 1 || h.LastError == "" {
		t.Fatalf("health %+v", h)
	}
	now = now.Add(time.Minute)
	d.outcome, d.err = Drop, errors.New("413")
	a.Drain(ctx)
	if h := a.Health(); h.BufferSnapshots != 0 || h.DroppedSnapshots != 1 {
		t.Fatalf("health after drop %+v", h)
	}
}

// check that one buffered snapshot whose body cant be read is set aside, counted and logged, and the ones behind it are still sent
func TestDrainSetsAsideUnreadable(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, _ := newTestAgent(t, d)
	var logs bytes.Buffer
	a.Buffer.Log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	a.Snapshot(ctx, true)
	a.Snapshot(ctx, true)
	// deleting the oldest body, as a volume error would leave it
	bodies, _ := filepath.Glob(filepath.Join(a.Buffer.Dir, "*.pb.zst"))
	if len(bodies) != 2 {
		t.Fatalf("%d buffered bodies, want 2", len(bodies))
	}
	if err := os.Remove(bodies[0]); err != nil {
		t.Fatal(err)
	}
	a.Drain(ctx)
	if len(d.got) != 1 || d.got[0].Sequence != 2 {
		t.Fatalf("sent %d snapshots, want the second one", len(d.got))
	}
	if h := a.Health(); h.BufferSnapshots != 0 || h.DroppedSnapshots != 1 {
		t.Fatalf("health %+v, want an empty buffer and one dropped", h)
	}
	if !strings.Contains(logs.String(), "set aside a snapshot that cant be read") {
		t.Fatalf("the unreadable snapshot was not logged:\n%s", logs.String())
	}
	if aside, _ := os.ReadDir(filepath.Join(a.Buffer.Dir, "aside")); len(aside) != 1 {
		t.Fatalf("%d files set aside, want its metadata", len(aside))
	}
}

// check that a snapshot is skipped, not signed without its cluster, while the fingerprint cant be read, and the fingerprint is kept once read
func TestSnapshotNeedsFingerprint(t *testing.T) {
	d := &fakeDest{outcome: Delivered}
	a, _ := newTestAgent(t, d)
	scheme := runtime.NewScheme()
	kubeSystem := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": "kube-system", "uid": "0b5e5a6e-acme-shop"}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		{Version: "v1", Resource: "nodes"}: "NodeList", {Version: "v1", Resource: "namespaces"}: "NamespaceList"}, kubeSystem)
	failing := true
	reads := 0
	dyn.PrependReactor("get", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		reads++
		if failing {
			return true, nil, errors.New("the API server is briefly unavailable")
		}
		return false, nil, nil
	})
	a.Capturer.Dynamic = dyn
	ctx := context.Background()
	a.Snapshot(ctx, true)
	if n, _, _ := a.Buffer.Stats(); n != 0 {
		t.Fatal("a snapshot was buffered without a fingerprint")
	}
	failing = false
	a.Snapshot(ctx, true)
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	if len(d.got) != 2 {
		t.Fatalf("sent %d, want 2", len(d.got))
	}
	for _, e := range d.got {
		body, err := snapshot.Decompress(e.Body)
		if err != nil {
			t.Fatal(err)
		}
		s, err := snapshot.Unmarshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if s.GetClusterFingerprint() != "0b5e5a6e-acme-shop" {
			t.Fatalf("snapshot %d has fingerprint %q", s.GetSequence(), s.GetClusterFingerprint())
		}
	}
	if reads != 2 {
		t.Fatalf("the fingerprint was read %d times, want once after the failure", reads)
	}
}

// forbiddenCollector wraps a collector and adds the finding a type the agent may not list gives
type forbiddenCollector struct{ collect.Collector }

func (f forbiddenCollector) Collect(ctx context.Context) (*collect.Result, error) {
	r, err := f.Collector.Collect(ctx)
	if err == nil {
		r.Findings = append(r.Findings, &snapshotv1alpha1.Finding{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: "LIST_FAILED",
			Message: "shop.acme.io/v1, Resource=carts: carts.shop.acme.io is forbidden"})
	}
	return r, err
}

// check that a type the capture couldnt read is named in the log, like a CRD added after the chart's RBAC was rendered
func TestSnapshotLogsUnreadTypes(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	a.Capturer.Collector = forbiddenCollector{a.Capturer.Collector}
	a.Snapshot(context.Background(), true)
	if !strings.Contains(logs.String(), "not read") || !strings.Contains(logs.String(), "carts.shop.acme.io") {
		t.Fatalf("the unread type was not logged:\n%s", logs.String())
	}
}

// check that a collector logs its sequence as collector_sequence, since the gatekeeper's is the one ingest sees, and the single agent as sequence
func TestCollectorSequenceLog(t *testing.T) {
	for _, collector := range []bool{false, true} {
		a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
		var logs bytes.Buffer
		a.Log = slog.New(slog.NewTextHandler(&logs, nil))
		a.Collector = collector
		a.Snapshot(context.Background(), true)
		a.Drain(context.Background())
		want, other := " sequence=1", " collector_sequence=1"
		if collector {
			want, other = other, want
		}
		for _, line := range []string{"msg=snapshot", "msg=sent"} {
			if !strings.Contains(logs.String(), line) {
				t.Fatalf("collector %v: no %s line:\n%s", collector, line, logs.String())
			}
		}
		if strings.Count(logs.String(), want) != 2 || strings.Contains(logs.String(), other) {
			t.Fatalf("collector %v: the snapshot and sent lines don't both log%s:\n%s", collector, want, logs.String())
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
