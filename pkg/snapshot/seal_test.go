// tests sealing snapshots as schema v1alpha2, reading both schemas back, zstd, and Ed25519 signatures

package snapshot

import (
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/resource"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// built takes nothing and gives back a small v1alpha1 snapshot of acme/shop objects, the way export builds one
func built(t *testing.T) *snapshotv1alpha1.Snapshot {
	t.Helper()
	cm := obj("v1", "ConfigMap", "shop", "web")
	cm.Object["data"] = map[string]any{"color": "teal"}
	s, err := Build(Meta{ID: "0193b6f0-0000-7000-8000-000000000001", CapturedAt: time.Unix(1765900000, 0).UTC(),
		Cluster:  &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.5.0"}},
		[]*resource.Object{cm, obj("apps/v1", "Deployment", "shop", "web")})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// check that a sealed snapshot round-trips through protobuf and zstd with its chain and object hashes, and Parse reads it
func TestSealRoundTrip(t *testing.T) {
	s := built(t)
	chain := Chain{Fingerprint: "kube-system-uid", Sequence: 7, Previous: strings.Repeat("ab", 32), ClusterID: "cl-acme", OrgID: "org-acme"}
	raw, err := Seal(s, chain)
	if err != nil {
		t.Fatal(err)
	}
	z, err := Compress(raw)
	if err != nil {
		t.Fatal(err)
	}
	// checking the compressed form is recognized as such and the plain form isnt
	if !IsCompressed(z) || IsCompressed(raw) {
		t.Fatal("IsCompressed told zstd and protobuf apart wrongly")
	}
	back, err := Parse(z)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(s, back) {
		t.Fatal("the snapshot changed on the way through Seal, Compress and Parse")
	}
	if back.GetSchemaVersion() != SchemaVersionV1alpha2 || back.GetSequence() != 7 || back.GetClusterFingerprint() != "kube-system-uid" ||
		back.GetPreviousSnapshotSha256() != chain.Previous || back.GetClusterId() != "cl-acme" || back.GetOrgId() != "org-acme" {
		t.Fatalf("chain not kept: %v", back)
	}
	// checking every object got its hash, and the hashes check out
	for _, r := range back.GetResources() {
		if len(r.GetSha256()) != 64 {
			t.Fatalf("%s/%s has no hash", r.GetKind(), r.GetName())
		}
	}
	if err := CheckObjects(back); err != nil {
		t.Fatal(err)
	}
	// a changed manifest no longer matches its hash
	back.Resources[0].ManifestJson = strings.Replace(back.Resources[0].ManifestJson, "teal", "pink", 1)
	if err := CheckObjects(back); err == nil {
		t.Fatal("CheckObjects passed a changed manifest")
	}
}

// check that this version reads both v1alpha1 and v1alpha2, and refuses a schema it doesnt know
func TestReadsBothSchemas(t *testing.T) {
	v1 := built(t)
	b1, err := Marshal(v1)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Unmarshal(b1); err != nil || s.GetSchemaVersion() != SchemaVersion {
		t.Fatalf("v1alpha1: %v, %v", s.GetSchemaVersion(), err)
	}
	b2, err := Seal(built(t), Chain{Sequence: 1})
	if err != nil {
		t.Fatal(err)
	}
	if s, err := Unmarshal(b2); err != nil || s.GetSchemaVersion() != SchemaVersionV1alpha2 {
		t.Fatalf("v1alpha2: %v, %v", s.GetSchemaVersion(), err)
	}
	// both also read back from the inspect JSON
	for _, b := range [][]byte{b1, b2} {
		s, _ := Unmarshal(b)
		j, err := MarshalInspectJSON(s)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Parse(j); err != nil {
			t.Fatalf("%s from JSON: %v", s.GetSchemaVersion(), err)
		}
	}
	v1.SchemaVersion = "setdrift.snapshot.v2"
	b3, _ := Marshal(v1)
	if _, err := Unmarshal(b3); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("a newer schema was read: %v", err)
	}
}

// check that a signature verifies, survives its .sig file, and fails for changed bytes or another key
func TestSignVerify(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	body, err := Seal(built(t), Chain{Sequence: 1})
	if err != nil {
		t.Fatal(err)
	}
	sig := Sign(key, body)
	f, err := MarshalSig(sig)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseSig(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := back.Verify(body); err != nil {
		t.Fatal(err)
	}
	if len(back.KeyID()) != 16 {
		t.Fatalf("key id %q", back.KeyID())
	}
	// a changed byte fails
	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-1] ^= 1
	if err := back.Verify(tampered); err == nil {
		t.Fatal("a changed snapshot verified")
	}
	// a signature from another key, with the hash fixed up to match, fails
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	forged := Sign(other, tampered)
	forged.PublicKey = sig.PublicKey
	if err := forged.Verify(tampered); err == nil {
		t.Fatal("a signature by another key verified")
	}
}

// check that Decompress refuses garbage rather than giving back bytes
func TestDecompressRefusesGarbage(t *testing.T) {
	if _, err := Decompress(append([]byte{0x28, 0xb5, 0x2f, 0xfd}, []byte("not zstd at all")...)); err == nil {
		t.Fatal("garbage decompressed")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
