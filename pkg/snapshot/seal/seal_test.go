// tests sealing, signing and compression on their own, pkg/snapshot's tests cover them through a built snapshot

package seal

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"runtime"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a sealed snapshot carries its chain and object hashes, its signature verifies, and it survives compression
func TestSealSignCompress(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Id: "0193b6f0-0000-7000-8000-000000000001",
		Resources: []*snapshotv1alpha1.Resource{{Kind: "ConfigMap", Namespace: "shop", Name: "settings", ManifestJson: `{"kind":"ConfigMap"}`}}}
	body, err := Seal(s, Chain{Fingerprint: "kube-system-uid", Sequence: 3, Previous: "abc", ClusterID: "cl-acme", OrgID: "org-acme"})
	if err != nil {
		t.Fatal(err)
	}
	if s.GetSchemaVersion() != SchemaVersionV1alpha2 || s.GetSequence() != 3 || s.GetClusterId() != "cl-acme" || CheckObjects(s) != nil {
		t.Fatalf("not sealed: %v", s)
	}
	s.Resources[0].ManifestJson = `{"kind":"Secret"}`
	if CheckObjects(s) == nil {
		t.Fatal("a changed manifest kept its hash")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sig := Sign(key, body)
	if err := sig.Verify(body); err != nil || sig.SHA256 != SHA256(body) {
		t.Fatalf("signature: %v", err)
	}
	if sig.Verify(append(body, 0)) == nil {
		t.Fatal("a changed body verified")
	}
	file, err := MarshalSig(sig)
	if err != nil {
		t.Fatal(err)
	}
	if back, err := ParseSig(file); err != nil || back != sig {
		t.Fatalf("signature file: %v", err)
	}
	if _, err := ParseSig([]byte("-----BEGIN PGP SIGNATURE-----")); !errors.Is(err, ErrNotSig) {
		t.Fatalf("another tool's signature: %v", err)
	}
	z, err := Compress(body)
	if err != nil || !IsCompressed(z) || IsCompressed(body) {
		t.Fatalf("compress: %v", err)
	}
	if raw, err := Decompress(z); err != nil || !bytes.Equal(raw, body) {
		t.Fatalf("decompress: %v", err)
	}
}

// check that compressing a 1 MiB snapshot allocates one encoder's worth, not one per core, so the collector's memory doesn't grow with its node's cores
func TestCompressOneEncoder(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(16))
	b := make([]byte, 1<<20)
	for i := range b {
		b[i] = byte(i * 7 % 251)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	if _, err := Compress(b); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if got := (after.TotalAlloc - before.TotalAlloc) >> 20; got > 40 {
		t.Errorf("compressing 1 MiB allocated %d MiB, want one encoder's, about 20 MiB", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
