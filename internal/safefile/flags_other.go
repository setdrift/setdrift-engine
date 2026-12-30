//go:build !unix

// the flags that open a file without following a link or waiting on a FIFO, none where the system doesnt have them

package safefile

// probeFlags are none, the system has no flag for either
const probeFlags = 0

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
