// Package uplink is what talks to SetDrift ingest and what it keeps on the volume: the ingest client, the state file with the signing key, certificate and chain, and the buffer of sealed snapshots
// the agent uses it in one pod, and in the split topology the gatekeeper uses it alone, so nothing here may import the code that reads or redacts a cluster
package uplink

import "time"

// Outcome is what a destination did with a snapshot
type Outcome int

const (
	// Delivered means the destination has it, or had it already
	Delivered Outcome = iota
	// Retry means try again later, the snapshot stays in the buffer
	Retry
	// Drop means the destination will never take it, retrying cant help, so it leaves the buffer and counts as dropped
	Drop
)

// SendTimeout is the most one send may take, long enough for a large snapshot on a slow link
const SendTimeout = 10 * time.Minute

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
