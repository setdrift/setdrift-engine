// checks the hashes in a snapshot and the signature file the agent writes beside it, so diff never compares a snapshot that changed after it was made

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// checkSignature takes a snapshot file's path, its bytes and the decoded snapshot, checks each object's hash, then the path's .sig file when theres one
// a hash or a SetDrift .sig that doesnt match is a terminal error, a .sig in another tool's format is noted and left alone
func checkSignature(w io.Writer, path string, raw []byte, s *snapshotv1alpha1.Snapshot) error {
	// invoking CheckObjects to check each object against its own hash, with or without a .sig, its defined in pkg/snapshot/seal.go
	if err := snapshot.CheckObjects(s); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	agent := s.GetSchemaVersion() == snapshot.SchemaVersionV1alpha2
	sigBytes, err := os.ReadFile(path + ".sig") //#nosec G304 -- the signature beside a snapshot file the user named
	// checking if theres no .sig, or the name with .sig is too long to exist, if so theres nothing to check
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENAMETOOLONG) {
		// the agent signs every snapshot it writes, so a missing .sig is worth saying
		if agent {
			fmt.Fprintf(w, "%s: no .sig beside it, so its signature was not checked\n", path)
		}
		return nil
	}
	if err != nil {
		return readError(path+".sig", err)
	}
	sig, err := snapshot.ParseSig(sigBytes)
	// checking if the .sig is another tool's, like GPG's, if so its left to that tool
	if errors.Is(err, snapshot.ErrNotSig) {
		fmt.Fprintf(w, "%s.sig: not a SetDrift signature, so it was ignored\n", path)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s.sig: %w", path, err)
	}
	// the signature covers the protobuf bytes, so a .pb.zst is decompressed first
	body := raw
	if snapshot.IsCompressed(raw) {
		if body, err = snapshot.Decompress(raw); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	// invoking Verify to check the signature, its defined in pkg/snapshot/sign.go
	if err := sig.Verify(body); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fmt.Fprintf(w, "%s: signature checked, signed by key %s (compare it with your agent's key, this check doesnt)\n", path, sig.KeyID())
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
