// tests sealing, signing and compression on their own, pkg/snapshot's tests cover them through a built snapshot

package seal

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"runtime"
	"strings"
	"testing"
	"testing/cryptotest"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that a sealed snapshot carries its chain and object hashes, its signature verifies, and it survives compression
func TestSealSignCompress(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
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

// check that compressing sets up one encoder whatever the CPU count, each one is about 4 MiB of match table, and an encoder per CPU was most of the gatekeeper's memory
func TestCompressOneEncoder(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(16))
	body := make([]byte, 200<<10)
	for i := range body {
		body[i] = byte(i * 7)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	z, err := Compress(body)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	// one encoder takes about 12 MiB with its history, sixteen took over 64
	if got := after.TotalAlloc - before.TotalAlloc; got > 24<<20 {
		t.Fatalf("compressing 200 KiB allocated %d MiB", got>>20)
	}
	if raw, err := Decompress(z); err != nil || !bytes.Equal(raw, body) {
		t.Fatalf("decompress: %v", err)
	}
}

// check that a body of two frames decompresses whole, the buffer is sized from the first frame's header alone
func TestDecompressFrames(t *testing.T) {
	a, b := bytes.Repeat([]byte("acme shop "), 1000), bytes.Repeat([]byte("web cart "), 50000)
	za, err := Compress(a)
	if err != nil {
		t.Fatal(err)
	}
	zb, err := Compress(b)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := Decompress(append(za, zb...)); err != nil || !bytes.Equal(raw, append(a, b...)) {
		t.Fatalf("decompress: %v", err)
	}
}

// check that a frame header claiming a size past the limit sizes nothing from it, and a hint never grows a buffer past the limit
func TestDecompressHeldToLimit(t *testing.T) {
	for _, fcs := range []uint64{1 << 62, MaxDecompressed + 1} {
		// the zstd magic, a descriptor for one segment with an 8-byte content size, the size, and no blocks
		body := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0}, binary.LittleEndian.AppendUint64(nil, fcs)...)
		if n := contentSize(body, MaxDecompressed); n != 0 {
			t.Fatalf("%d: hint %d", fcs, n)
		}
		if _, err := Decompress(body); err == nil {
			t.Fatalf("%d: a frame with no blocks decompressed", fcs)
		}
	}
	const limit = 1000
	for _, c := range []struct{ hint, have int }{{1 << 40, 10}, {0, 5000}, {10, 999}, {limit, limit}} {
		in := strings.NewReader(strings.Repeat("a", c.have))
		b, err := readLimited(in, c.hint, limit)
		if err != nil || len(b) != min(c.have, limit+1) || cap(b) > limit+1+bytes.MinRead {
			t.Fatalf("hint %d, %d bytes: read %d into %d, %v", c.hint, c.have, len(b), cap(b), err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
