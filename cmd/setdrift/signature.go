// checks the signature file the agent writes beside each snapshot, so diff never compares a snapshot that changed after it was signed

package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// checkSignature takes a snapshot file's path, its bytes and the decoded snapshot, and checks the path's .sig file when theres one
// no .sig means nothing to check, export doesnt sign, a .sig that doesnt match is a terminal error
func checkSignature(w io.Writer, path string, raw []byte, s *snapshotv1alpha1.Snapshot) error {
	sigBytes, err := os.ReadFile(path + ".sig") //#nosec G304 -- the signature beside a snapshot file the user named
	// checking if theres no .sig, if so theres nothing to check
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return readError(path+".sig", err)
	}
	sig, err := snapshot.ParseSig(sigBytes)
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
	// invoking CheckObjects to check each object against its own hash, its defined in pkg/snapshot/seal.go
	if err := snapshot.CheckObjects(s); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	fmt.Fprintf(w, "%s: signature checked, signed by key %s\n", path, sig.KeyID())
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
