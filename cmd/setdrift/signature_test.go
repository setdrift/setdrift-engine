// tests that diff reads the agent's signed .pb.zst files, checks each .sig, and refuses a changed one

package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/cryptotest"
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
	cryptotest.SetGlobalRandom(t, 1)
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
	cryptotest.SetGlobalRandom(t, 1)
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

// check that diff refuses an object whose manifest doesnt match its hash, even with no .sig beside the file
func TestDiffChecksHashesWithoutSig(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	dir := t.TempDir()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a := writeSigned(t, dir, "a", key, 1, "teal")
	b := writeSigned(t, dir, "b", key, 2, "green")
	// changing b's manifest but keeping its recorded hash, and removing its .sig
	z, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	s, err := snapshot.Parse(z)
	if err != nil {
		t.Fatal(err)
	}
	s.Resources[0].ManifestJson = strings.Replace(s.Resources[0].ManifestJson, "green", "pink", 1)
	body, err := snapshot.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if z, err = snapshot.Compress(body); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, z, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b + ".sig"); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := runCmd(t, "diff", a, b)
	if err == nil || !strings.Contains(err.Error(), "does not match its recorded SHA-256") {
		t.Fatalf("a changed object was compared: %v\n%s", err, stderr)
	}
	// snapshot json refuses it too
	if _, _, err := runCmd(t, "snapshot", "json", b); err == nil {
		t.Fatal("snapshot json printed a changed object")
	}
}

// check that diff notes an agent file with no .sig, and ignores a .sig in another tool's format, like GPG's binary one
func TestDiffNotesMissingAndForeignSig(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	dir := t.TempDir()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a := writeSigned(t, dir, "a", key, 1, "teal")
	b := writeSigned(t, dir, "b", key, 2, "green")
	if err := os.Remove(a + ".sig"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b+".sig", []byte{0x89, 0x01, 0x33, 0x04, 0x00}, 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := runCmd(t, "diff", a, b)
	if err != nil {
		t.Fatalf("diff failed on a foreign .sig: %v\n%s", err, stderr)
	}
	if !strings.Contains(stderr, "no .sig beside it") || !strings.Contains(stderr, "not a SetDrift signature, so it was ignored") {
		t.Fatalf("expected both notes:\n%s", stderr)
	}
	if !strings.Contains(stdout, "color") {
		t.Fatalf("diff did not show the change:\n%s", stdout)
	}
	// a JSON .sig that isnt ours is ignored the same way, one that is ours but wrong still fails
	if err := os.WriteFile(b+".sig", []byte(`{"payloadType":"x"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := runCmd(t, "diff", a, b); err != nil {
		t.Fatalf("diff failed on another tool's JSON .sig: %v\n%s", err, stderr)
	}
	if err := os.WriteFile(b+".sig", []byte(`{"algorithm":"ed25519","sha256":"00","public_key":"","signature":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCmd(t, "diff", a, b); err == nil {
		t.Fatal("a broken SetDrift .sig was accepted")
	}
}

// check that a snapshot whose name is too long to add .sig to still compares
func TestDiffLongName(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	dir := t.TempDir()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	a := writeSigned(t, dir, "a", key, 1, "teal")
	b := writeSigned(t, dir, "b", key, 2, "green")
	long := filepath.Join(dir, strings.Repeat("x", 250)+".pb")
	z, err := os.ReadFile(b)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(long, z, 0o600); err != nil {
		t.Skipf("this file system refuses the name: %v", err)
	}
	if _, stderr, err := runCmd(t, "diff", a, long); err != nil {
		t.Fatalf("diff failed on a long name: %v\n%s", err, stderr)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
