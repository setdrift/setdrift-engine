// Package seal seals, signs and compresses a snapshot as the agent sends it, schema v1alpha2 with a hash per object and the chain to the previous snapshot
// its apart from pkg/snapshot so the gatekeeper can seal and sign without linking the code that builds a snapshot from a cluster, pkg/snapshot gives every name here under its own
package seal

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/proto"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// SchemaVersionV1alpha2 identifies the schema the agent writes, v1alpha1 plus the chain fields and a hash per object
// it shares v1alpha1's message, so pkg/snapshot reads both
const SchemaVersionV1alpha2 = "setdrift.snapshot.v1alpha2"

// MaxDecompressed caps what Decompress gives back, so a small file cant expand into all the memory there is
// the largest snapshots measured are about 10 MB of protobuf
const MaxDecompressed = 512 << 20

// zstdMagic starts every zstd frame
var zstdMagic = []byte{0x28, 0xb5, 0x2f, 0xfd}

// Chain is what ties a snapshot to its cluster and to the one before it, the agent keeps it between snapshots
type Chain struct {
	// the kube-system namespace's UID
	Fingerprint string
	// this snapshot's number, from 1
	Sequence uint64
	// hex SHA-256 of the previous snapshot's protobuf bytes, empty for the first
	Previous string
	// the cluster and org ingest enrolled the agent as, empty without enrollment
	ClusterID string
	OrgID     string
}

// Seal takes a built snapshot and its chain, stamps schema v1alpha2, the chain and each object's hash, and gives back its protobuf bytes
// the bytes are what the agent hashes and signs, so theyre encoded once here and never again
func Seal(s *snapshotv1alpha1.Snapshot, c Chain) ([]byte, error) {
	s.SchemaVersion = SchemaVersionV1alpha2
	s.ClusterFingerprint = c.Fingerprint
	s.Sequence = c.Sequence
	s.PreviousSnapshotSha256 = c.Previous
	s.ClusterId = c.ClusterID
	s.OrgId = c.OrgID
	// hashing each object, so ingest can tell which ones changed and check each one
	for _, r := range s.Resources {
		r.Sha256 = ObjectSHA256(r)
	}
	return Marshal(s)
}

// Marshal takes a snapshot and encodes it as deterministic protobuf, so the same snapshot always gives the same bytes
func Marshal(s *snapshotv1alpha1.Snapshot) ([]byte, error) {
	return proto.MarshalOptions{Deterministic: true}.Marshal(s)
}

// ObjectSHA256 takes a resource and gives back the hex SHA-256 of its manifest, the hash Seal records
func ObjectSHA256(r *snapshotv1alpha1.Resource) string {
	sum := sha256.Sum256([]byte(r.GetManifestJson()))
	return hex.EncodeToString(sum[:])
}

// CheckObjects takes a snapshot and fails on the first object whose recorded hash doesnt match its manifest
// a v1alpha1 snapshot records none, so it always passes
func CheckObjects(s *snapshotv1alpha1.Snapshot) error {
	for _, r := range s.GetResources() {
		// checking if the object has a hash that doesnt match, an object without one is from v1alpha1
		if r.GetSha256() != "" && r.GetSha256() != ObjectSHA256(r) {
			return fmt.Errorf("%s %s/%s: its manifest does not match its recorded SHA-256", r.GetKind(), r.GetNamespace(), r.GetName())
		}
	}
	return nil
}

// SHA256 takes a snapshot's protobuf bytes and gives back their hex SHA-256, the hash a snapshot is signed by and the next one names
func SHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// IsCompressed tells if b is zstd, like the agent's .pb.zst files
func IsCompressed(b []byte) bool { return bytes.HasPrefix(b, zstdMagic) }

// Compress takes protobuf bytes and gives back their zstd encoding, the form the agent sends and stores
// one encoder, made for the call: an encoder sets up one match table per CPU unless told otherwise, about 4 MiB each, and EncodeAll only ever uses one
func Compress(b []byte) ([]byte, error) {
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression), zstd.WithEncoderConcurrency(1), zstd.WithLowerEncoderMem(true))
	if err != nil {
		return nil, err
	}
	defer func() { _ = enc.Close() }()
	return enc.EncodeAll(b, make([]byte, 0, len(b)/8)), nil
}

// Decompress takes zstd bytes and gives back what they encode, refusing more than MaxDecompressed
func Decompress(b []byte) ([]byte, error) {
	dec, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderMaxMemory(MaxDecompressed), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	// reading one byte past the cap, so a body that hits it exactly is told from one that goes over
	out, err := readLimited(dec, contentSize(b, MaxDecompressed), MaxDecompressed)
	if err != nil {
		return nil, fmt.Errorf("zstd: %w", err)
	}
	if len(out) > MaxDecompressed {
		return nil, errors.New("zstd: decompressed size is over the limit")
	}
	return out, nil
}

// contentSize gives the size a zstd frame says it decompresses to, at most limit, and 0 when it doesnt say
// its only a hint for sizing a buffer, the frame can still decode to more or less
func contentSize(b []byte, limit int) int {
	var h zstd.Header
	if h.Decode(b) != nil || !h.HasFCS || h.FrameContentSize > uint64(limit) {
		return 0
	}
	return int(h.FrameContentSize)
}

// readLimited reads r to its end like io.ReadAll of an io.LimitReader of limit+1 bytes, one past the limit so a stream over it is told from one at it
// the buffer starts sized for the size hint, like a zstd frame's content size, and never grows past limit+1 and bytes.MinRead, whatever the hint or the stream says
// so a snapshot is read into one buffer, not one doubled over and over, and a stream that outgrows its hint can't double it past the limit
func readLimited(r io.Reader, size, limit int) ([]byte, error) {
	ceiling := limit + 1 + bytes.MinRead
	// the bytes.MinRead spare lets the end of a stream of the hinted size be found without growing
	b := make([]byte, 0, min(max(size, 0), limit+1)+bytes.MinRead)
	r = io.LimitReader(r, int64(limit)+1)
	for {
		if len(b) == cap(b) {
			// growing by doubling, as append does, held to the ceiling, the limited reader never gives more than limit+1
			grown := make([]byte, len(b), min(2*cap(b), ceiling))
			copy(grown, b)
			b = grown
		}
		n, err := r.Read(b[len(b):cap(b)])
		b = b[:len(b)+n]
		if errors.Is(err, io.EOF) {
			return b, nil
		}
		if err != nil {
			return b, err
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
