// tests the second security gap hunt's cases on the agent's side: the pipeline the agent runs drops every value, the gatekeeper passes what it gives back,
// and the gatekeeper stops a snapshot that still holds a copy of a Secret or a token under base64 and gzip, the backstop for a collector that missed one

package redactparity_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/leakfixture"
	"setdrift.io/setdrift-engine/internal/testguard"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

const (
	gapID          = "0193f2a0-7b1c-7e5d-9a44-1c2d3e4f5a6b"
	gapFingerprint = "3f8a2b1c-9d4e-4f6a-8b7c-0d1e2f3a4b5c"
)

// gapSnapshot runs the cases through the pipeline the agent runs, as the agent reads a cluster, and gives back its snapshot
func gapSnapshot(t *testing.T, now time.Time) *snapshotv1alpha1.Snapshot {
	t.Helper()
	dir := t.TempDir()
	for i, c := range leakfixture.Cases() {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.yaml", i)), c.YAML(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := pipeline.New(collect.FileSource{Dir: dir}).Run(context.Background(), snapshot.Meta{ID: gapID, CapturedAt: now,
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// gapBody seals and compresses a snapshot the way the collector does
func gapBody(t *testing.T, s *snapshotv1alpha1.Snapshot) []byte {
	t.Helper()
	raw, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: gapFingerprint, Sequence: 1})
	if err != nil {
		t.Fatal(err)
	}
	z, err := snapshot.Compress(raw)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

// check that the agent's pipeline drops every value of every case from its snapshot, plain or under base64 and gzip
func TestGapHuntValuesDontReachTheSnapshot(t *testing.T) {
	s := gapSnapshot(t, time.Now())
	text, err := protojson.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	all := string(text)
	// the manifests are JSON inside JSON, each is checked as it is too
	for _, r := range s.GetResources() {
		all += "\n" + r.GetManifestJson()
	}
	for _, c := range leakfixture.Cases() {
		if found := leakfixture.Holds(all, c.Values); len(found) > 0 {
			t.Errorf("the snapshot holds %d values of %s", len(found), c)
		}
	}
}

// check that the gatekeeper passes what the agent's pipeline makes of every case, so the fix never locks a healthy collector down
// the agent never reads a Secret, so the Secrets are left out as its collector leaves them
func TestGapHuntPipelinePassesGatekeeper(t *testing.T) {
	now := time.Now()
	s := gapSnapshot(t, now)
	var kept []*snapshotv1alpha1.Resource
	for _, r := range s.GetResources() {
		if !(r.GetApiVersion() == "v1" && r.GetKind() == "Secret") {
			kept = append(kept, r)
		}
	}
	s.Resources = kept
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
}

// check that the gatekeeper stops an object a collector didnt redact, a copy of a Secret in an annotation, plain or encoded, and a strong token under layers of base64 and gzip
func TestGatekeeperStopsEncodedCopies(t *testing.T) {
	secret := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"password":"Hunter2Hunter2"}}`
	token := "ghp" + "_" + strings.Repeat("a1B2", 9)
	cases := []struct{ name, value, rule string }{
		{"plain Secret copy", secret, "not-redacted"},
		{"wrangler Secret copy", leakfixture.GzipBase64(secret), "not-redacted"},
		{"base64 Secret copy", base64.StdEncoding.EncodeToString([]byte(secret)), "not-redacted"},
		{"Secret copy under two layers", leakfixture.GzipBase64(leakfixture.GzipBase64(secret)), "not-redacted"},
		{"token gzipped", leakfixture.GzipBase64(`{"env":[{"name":"T","value":"` + token + `"}]}`), "credential:github-token"},
		{"token under four layers", leakfixture.GzipBase64(leakfixture.GzipBase64("token: " + token)), "credential:github-token"},
	}
	now := time.Now()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			quoted, err := json.Marshal(c.value)
			if err != nil {
				t.Fatal(err)
			}
			manifest := `{"apiVersion":"v1","data":{"mode":"debug"},"kind":"ConfigMap","metadata":{"annotations":{"shop.example.com/state":` + string(quoted) + `},"name":"web","namespace":"shop"}}`
			s := &snapshotv1alpha1.Snapshot{Id: gapID, Cluster: &snapshotv1alpha1.Cluster{Name: "acme"},
				Producer:  &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"},
				Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: manifest}}}
			s.CapturedAt = timestamppb.New(now)
			_, v := contract.Check(context.Background(), gapBody(t, s), now)
			if v == nil || v.Rule != c.rule {
				t.Fatalf("got %v, want %s", v, c.rule)
			}
		})
	}
}

// check that the gatekeeper stops each of the third review's Secret copies in an annotation as a collector that missed it would send it
// raw deflate has no header to tell it by, the gatekeeper reads it too, on bytes that arent text, as the collector does
func TestGatekeeperStopsReviewCopies(t *testing.T) {
	now := time.Now()
	n := 0
	for _, c := range leakfixture.Cases() {
		meta, _ := c.Object["metadata"].(map[string]any)
		ann, _ := meta["annotations"].(map[string]any)
		if !strings.HasPrefix(c.Row, "REV-") || ann["acme.io/state"] == nil {
			continue
		}
		n++
		t.Run(c.Name, func(t *testing.T) {
			b, err := json.Marshal(c.Object)
			if err != nil {
				t.Fatal(err)
			}
			s := &snapshotv1alpha1.Snapshot{Id: gapID, Cluster: &snapshotv1alpha1.Cluster{Name: "acme"},
				Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}, CapturedAt: timestamppb.New(now),
				Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: meta["name"].(string), ManifestJson: string(b)}}}
			if _, v := contract.Check(context.Background(), gapBody(t, s), now); v == nil || v.Rule != "not-redacted" {
				t.Fatalf("got %v, want not-redacted", v)
			}
		})
	}
	if n < 10 {
		t.Fatalf("only %d cases", n)
	}
}

// check that the gatekeeper passes what the agent's pipeline makes of a gzipped value cut short or too long to inflate in full, the collector replaces both before the gatekeeper would lock down on them
func TestCutStreamPipelinePassesGatekeeper(t *testing.T) {
	full := leakfixture.GzipBase64(strings.Repeat("region: us-east-1\n", 4096))
	raw, _ := base64.StdEncoding.DecodeString(full)
	cut := base64.StdEncoding.EncodeToString(raw[:len(raw)-12])
	long := leakfixture.GzipBase64(strings.Repeat("line of the shop's settings, region us-east-1\n", 1<<15))
	obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "cut", "namespace": "shop", "annotations": map[string]any{"acme.io/state": cut}},
		"data":     map[string]any{"settings": cut, "long": long, "notes": "owner: team-web\nblob: " + cut + "\n"}}
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cut.yaml"), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	s, err := pipeline.New(collect.FileSource{Dir: dir}).Run(context.Background(), snapshot.Meta{ID: gapID, CapturedAt: now,
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
	}
}

// pipelineObjects runs objects through the agent's pipeline, as the agent reads a cluster, and gives back the snapshot's body
func pipelineObjects(t *testing.T, now time.Time, objs ...map[string]any) []byte {
	t.Helper()
	dir := t.TempDir()
	for i, obj := range objs {
		b, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%02d.yaml", i)), append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s, err := pipeline.New(collect.FileSource{Dir: dir}).Run(context.Background(), snapshot.Meta{ID: gapID, CapturedAt: now,
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}})
	if err != nil {
		t.Fatal(err)
	}
	return gapBody(t, s)
}

// settingsText gives back about n bytes of a settings file with nothing secret in it, its owners random and made at run time
func settingsText(r *rand.Rand, n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %d of the shop's settings, region us-east-1, owner team-%d\n", i, r.IntN(1000))
	}
	return b.String()
}

// check that the gatekeeper passes what the agent's pipeline makes of each value the gatekeeper stops on as it inflates, so the two agree and a real cluster doesnt lock down
// raw deflate and zstd cut short, zstd past the budget whole and with the budget partly spent, twelve gzipped values that only together run past it, and a trust bundle of random lines
// each one locks the gatekeeper down when it meets it directly, so the collector must have replaced it
func TestInflatePipelinePassesGatekeeper(t *testing.T) {
	testguard.Heavy(t)
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 29))
	text := settingsText(r, 64<<10)
	half := func(b []byte) string { return base64.StdEncoding.EncodeToString(b[:len(b)/2]) }
	b64 := base64.StdEncoding.EncodeToString
	cm := func(name string, data, ann map[string]any) map[string]any {
		m := map[string]any{"name": name, "namespace": "shop"}
		if ann != nil {
			m["annotations"] = ann
		}
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": m, "data": data}
	}
	logs := map[string]any{}
	for i := range 12 {
		logs[fmt.Sprintf("log-%02d.gz", i)] = leakfixture.GzipBase64(settingsText(r, 900<<10))
	}
	var bundle strings.Builder
	raw := make([]byte, 48)
	for range 3000 {
		for j := range raw {
			raw[j] = byte(r.Uint32())
		}
		bundle.WriteString(b64(raw) + "\n")
	}
	cases := map[string]map[string]any{
		"cut deflate":    cm("cut-deflate", map[string]any{"settings": half(leakfixture.Deflate(text)), "notes": "owner: team-web\nblob: " + half(leakfixture.Deflate(text))}, map[string]any{"acme.io/state": half(leakfixture.Deflate(text))}),
		"cut zstd":       cm("cut-zstd", map[string]any{"settings": half(leakfixture.Zstd(text))}, map[string]any{"acme.io/state": half(leakfixture.Zstd(text))}),
		"zstd too large": cm("big-zstd", map[string]any{"settings": b64(leakfixture.Zstd(settingsText(r, 9<<20)))}, map[string]any{"acme.io/state": b64(leakfixture.Zstd(settingsText(r, 5<<20)))}),
		"zstd after gzip": cm("spent-zstd", map[string]any{"a": leakfixture.GzipBase64(settingsText(r, 3<<20)), "b": b64(leakfixture.Zstd(settingsText(r, 3<<20)))},
			map[string]any{"acme.io/state": leakfixture.GzipBase64(settingsText(r, 2<<20))}),
		"twelve gzipped logs": cm("logs", logs, nil),
		"a trust bundle":      cm("bundle", map[string]any{"ca.crt": "-----BEGIN CERTIFICATE-----\n" + bundle.String() + "-----END CERTIFICATE-----\n"}, nil),
	}
	now := time.Now()
	for name, obj := range cases {
		t.Run(name, func(t *testing.T) {
			// the gatekeeper meeting the object directly stops it, but for the trust bundle
			m, _ := json.Marshal(obj)
			direct := &snapshotv1alpha1.Snapshot{Id: gapID, Cluster: &snapshotv1alpha1.Cluster{Name: "acme"},
				Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.6.0-test"}, CapturedAt: timestamppb.New(now), Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: obj["metadata"].(map[string]any)["name"].(string), ManifestJson: string(m)}}}
			_, v := contract.Check(context.Background(), gapBody(t, direct), now)
			if !strings.HasPrefix(name, "a trust bundle") && !strings.HasPrefix(name, "cut") && (v == nil || v.Rule != "inflate-limit") {
				t.Fatalf("the gatekeeper meeting it directly: %v", v)
			}
			if _, v := contract.Check(context.Background(), pipelineObjects(t, now, obj), now); v != nil {
				t.Fatalf("the pipeline's snapshot broke the contract: %v", v)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
