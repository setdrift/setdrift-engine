// tests that diff reads the agent's signed .pb.zst files, checks each .sig, and refuses a changed one

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// writeSigned takes a directory, a file name, a key and a ConfigMap value, and writes a signed agent snapshot holding that ConfigMap
func writeSigned(t *testing.T, dir, name string, key ed25519.PrivateKey, seq uint64, color string) string {
	t.Helper()
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "shop"}, "data": map[string]any{"color": color}}}
	s, err := snapshot.Build(snapshot.Meta{ID: name, CapturedAt: time.Unix(1765900000+int64(seq)*60, 0).UTC(),
		Cluster: &snapshotv1alpha1.Cluster{Name: "acme"}, Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent"}},
		[]*resource.Object{resource.New(u)})
	if err != nil {
		t.Fatal(err)
	}
	body, err := snapshot.Seal(s, snapshot.Chain{Sequence: seq})
	if err != nil {
		t.Fatal(err)
	}
	z, err := snapshot.Compress(body)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := snapshot.MarshalSig(snapshot.Sign(key, body))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name+".pb.zst")
	if err := os.WriteFile(path, z, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".sig", sig, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// check that diff compares two signed agent files and says it checked both signatures
func TestDiffSignedSnapshots(t *testing.T) {
	dir := t.TempDir()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a := writeSigned(t, dir, "a", key, 1, "teal")
	b := writeSigned(t, dir, "b", key, 2, "green")
	stdout, stderr, _ := runCmd(t, "diff", a, b)
	if strings.Count(stderr, "signature checked") != 2 {
		t.Fatalf("expected two signature checks:\n%s", stderr)
	}
	if !strings.Contains(stdout, "color") {
		t.Fatalf("diff did not show the change:\n%s", stdout)
	}
	// snapshot json reads the .pb.zst too
	if out, stderr, err := runCmd(t, "snapshot", "json", a); err != nil || !strings.Contains(out, "setdrift.snapshot.v1alpha2") {
		t.Fatalf("snapshot json: %v\n%s", err, stderr)
	}
}

// check that diff refuses a snapshot whose bytes changed after signing, or whose .sig is from another snapshot
func TestDiffRefusesTamperedSnapshot(t *testing.T) {
	dir := t.TempDir()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a := writeSigned(t, dir, "a", key, 1, "teal")
	b := writeSigned(t, dir, "b", key, 2, "green")
	// swapping b's body for another validly compressed snapshot, keeping b's .sig
	c := writeSigned(t, dir, "c", key, 3, "pink")
	body, err := os.ReadFile(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runCmd(t, "diff", a, b)
	if err == nil || !strings.Contains(err.Error()+stderr, "signature does not match") {
		t.Fatalf("a changed snapshot was compared: %v\n%s", err, stderr)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
