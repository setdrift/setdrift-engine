// the names of internal/uplink this package's API is written in, the ingest client, state store and buffer live there so the gatekeeper links them without the collector

package agent

import (
	"time"

	"setdrift.io/setdrift-engine/internal/uplink"
)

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

// gateSendTimeout is the most one send to the gatekeeper may take, longer than SendTimeout, as the gatekeeper checks the snapshot before it answers, and the hop is inside the cluster
// the gatekeeper's prescan refuses a snapshot whose check it guesses would read past 256 MiB (prescanBudget in internal/gatekeeper/contract), about 47 s of CPU on one core,
// which is 39 minutes at 20m of CPU when the node is busy, under the gatekeeper's request of 50m, so 45 minutes lets the costliest check it lets through answer in time
// the largest real-looking snapshot measured, 174 MiB read in 30 s of CPU, takes 25 minutes that way, and a typical 10 MB one 3 minutes
// a check the collector stopped waiting for still finishes, and the gatekeeper answers the next try from it, so a longer wait is never needed for a snapshot to go through
const gateSendTimeout = 45 * time.Minute

// ContentType is the snapshot body's media type on the wire
const ContentType = uplink.ContentType

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
