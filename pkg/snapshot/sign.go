// signs and checks snapshots with Ed25519, the agent signs each one and setdrift diff checks the .sig file beside it

package snapshot

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// SigAlgorithm names the one algorithm a .sig file uses
const SigAlgorithm = "ed25519"

// Signature is a .sig file, what signed a snapshot and how to check it
// the signature is over the SHA-256 of the uncompressed protobuf bytes, the same as the agent's X-SetDrift-Signature header
type Signature struct {
	// always ed25519
	Algorithm string `json:"algorithm"`
	// hex SHA-256 of the uncompressed protobuf bytes
	SHA256 string `json:"sha256"`
	// base64 of the 32-byte Ed25519 public key that signed it
	PublicKey string `json:"public_key"`
	// base64 of the 64-byte Ed25519 signature over the 32-byte digest
	Signature string `json:"signature"`
}

// Sign takes a private key and a snapshot's protobuf bytes and signs the SHA-256 of the bytes
func Sign(key ed25519.PrivateKey, body []byte) Signature {
	sum := sha256.Sum256(body)
	return Signature{
		Algorithm: SigAlgorithm,
		SHA256:    hex.EncodeToString(sum[:]),
		PublicKey: base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, sum[:])),
	}
}

// Verify takes a snapshot's protobuf bytes and checks the signature is the named key's over them
// it proves the bytes are what that key signed, not who holds the key, compare KeyID with the key you expect for that
func (s Signature) Verify(body []byte) error {
	// checking the algorithm, a file naming another one isnt ours
	if s.Algorithm != SigAlgorithm {
		return fmt.Errorf("signature algorithm %q is not supported (supported: %s)", s.Algorithm, SigAlgorithm)
	}
	pub, err := base64.StdEncoding.DecodeString(s.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("signature: the public key is not a base64 Ed25519 key")
	}
	sig, err := base64.StdEncoding.DecodeString(s.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("signature: not a base64 Ed25519 signature")
	}
	sum := sha256.Sum256(body)
	// checking the recorded hash too, so a mismatch says the file changed rather than only that the signature failed
	if s.SHA256 != hex.EncodeToString(sum[:]) {
		return errors.New("signature does not match: the snapshot changed after it was signed")
	}
	if !ed25519.Verify(pub, sum[:], sig) {
		return errors.New("signature does not match: it was not made by this key over this snapshot")
	}
	return nil
}

// KeyID gives back a short, stable name for the signing key, the first 16 hex digits of its SHA-256, for people to compare
func (s Signature) KeyID() string {
	pub, _ := base64.StdEncoding.DecodeString(s.PublicKey)
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:8])
}

// MarshalSig takes a signature and encodes it as the JSON of a .sig file
func MarshalSig(s Signature) ([]byte, error) {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ErrNotSig says a .sig file isnt in SetDrift's format, like a GPG or cosign signature with the same name
var ErrNotSig = errors.New("not a SetDrift signature file")

// ParseSig takes the bytes of a .sig file and decodes them, giving back ErrNotSig for a file in another tool's format
func ParseSig(b []byte) (Signature, error) {
	var s Signature
	if err := json.Unmarshal(b, &s); err != nil {
		return s, fmt.Errorf("%w: %w", ErrNotSig, err)
	}
	// checking if it names an algorithm, JSON without one is someone else's
	if s.Algorithm == "" {
		return s, ErrNotSig
	}
	return s, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
