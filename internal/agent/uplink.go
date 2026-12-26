// the names of internal/uplink this package's API is written in, the ingest client, state store and buffer live there so the gatekeeper links them without the collector

package agent

import "setdrift.io/setdrift-engine/internal/uplink"

type (
	// Entry is one signed snapshot waiting to be sent
	Entry = uplink.Entry
	// Buffer keeps signed snapshots on a volume until a destination takes them
	Buffer = uplink.Buffer
	// State is the signing key, certificate and snapshot chain
	State = uplink.State
	// Store loads and saves the state
	Store = uplink.Store
	// FileStore keeps the state in a file on the volume
	FileStore = uplink.FileStore
	// MemoryStore keeps the state in memory, for a key that is never used again
	MemoryStore = uplink.MemoryStore
	// Ingest is the SetDrift ingest destination
	Ingest = uplink.Ingest
	// Outcome is what a destination did with a snapshot
	Outcome = uplink.Outcome
)

// what a destination did with a snapshot, see uplink.Outcome
const (
	Delivered = uplink.Delivered
	Retry     = uplink.Retry
	Drop      = uplink.Drop
)

// SendTimeout is the most one send may take
const SendTimeout = uplink.SendTimeout

// ContentType is the snapshot body's media type on the wire
const ContentType = uplink.ContentType

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
