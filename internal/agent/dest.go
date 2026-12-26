// defines where snapshots go, and the local directory destination used for tests and for reading the agent's files with setdrift diff

package agent

import (
	"context"
	"os"
	"path/filepath"

	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// Destination is anything the agent sends signed snapshots to
type Destination interface {
	// Name says what it is for logs, never with a credential
	Name() string
	// Send takes an entry and delivers it, the error says why when it wasnt delivered
	Send(ctx context.Context, e Entry) (Outcome, error)
}

// DirDestination writes each snapshot as <id>.pb.zst with <id>.pb.zst.sig beside it, the files setdrift diff reads
type DirDestination struct {
	// the directory, made when missing
	Dir string
}

// Name says its a directory
func (d DirDestination) Name() string { return "dir " + d.Dir }

// Send writes the signature first and the snapshot second, so a snapshot file is never there without its signature
func (d DirDestination) Send(_ context.Context, e Entry) (Outcome, error) {
	if err := os.MkdirAll(d.Dir, 0o700); err != nil {
		return Retry, err
	}
	sig, err := snapshot.MarshalSig(e.Signature)
	if err != nil {
		return Drop, err
	}
	path := filepath.Join(d.Dir, e.ID+".pb.zst")
	if err := uplink.WriteFile(path+".sig", sig); err != nil {
		return Retry, err
	}
	if err := uplink.WriteFile(path, e.Body); err != nil {
		return Retry, err
	}
	return Delivered, nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
