// the names of pkg/snapshot/seal under this package, sealing, signing and compressing live there so the gatekeeper links them without the rest of this package

package snapshot

import (
	"crypto/ed25519"

	"setdrift.io/setdrift-engine/pkg/snapshot/seal"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// MaxDecompressed caps what Decompress gives back, so a small file cant expand into all the memory there is
const MaxDecompressed = seal.MaxDecompressed

// SigAlgorithm names the one algorithm a .sig file uses
const SigAlgorithm = seal.SigAlgorithm

// ErrNotSig is what ParseSig gives for a file that isnt a signature
var ErrNotSig = seal.ErrNotSig

// Chain is what ties a snapshot to its cluster and to the one before it, the agent keeps it between snapshots
type Chain = seal.Chain

// Signature is a .sig file, what signed a snapshot and how to check it
type Signature = seal.Signature

// Seal takes a built snapshot and its chain, stamps schema v1alpha2, the chain and each object's hash, and gives back its protobuf bytes
func Seal(s *snapshotv1alpha1.Snapshot, c Chain) ([]byte, error) { return seal.Seal(s, c) }

// ObjectSHA256 takes a resource and gives back the hex SHA-256 of its manifest, the hash Seal records
func ObjectSHA256(r *snapshotv1alpha1.Resource) string { return seal.ObjectSHA256(r) }

// CheckObjects takes a snapshot and fails on the first object whose recorded hash doesnt match its manifest
func CheckObjects(s *snapshotv1alpha1.Snapshot) error { return seal.CheckObjects(s) }

// SHA256 takes a snapshot's protobuf bytes and gives back their hex SHA-256
func SHA256(b []byte) string { return seal.SHA256(b) }

// IsCompressed tells if b is zstd, like the agent's .pb.zst files
func IsCompressed(b []byte) bool { return seal.IsCompressed(b) }

// Compress takes protobuf bytes and gives back their zstd encoding, the form the agent sends and stores
func Compress(b []byte) ([]byte, error) { return seal.Compress(b) }

// Decompress takes zstd bytes and gives back what they encode, refusing more than MaxDecompressed
func Decompress(b []byte) ([]byte, error) { return seal.Decompress(b) }

// Sign takes a private key and a snapshot's protobuf bytes and signs the SHA-256 of the bytes
func Sign(key ed25519.PrivateKey, body []byte) Signature { return seal.Sign(key, body) }

// MarshalSig takes a signature and encodes it as the JSON of a .sig file
func MarshalSig(s Signature) ([]byte, error) { return seal.MarshalSig(s) }

// ParseSig takes the bytes of a .sig file and decodes them
func ParseSig(b []byte) (Signature, error) { return seal.ParseSig(b) }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
