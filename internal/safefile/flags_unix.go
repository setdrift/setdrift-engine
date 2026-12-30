//go:build unix

// the flags that open a file without following a link or waiting on a FIFO, where the system has them

package safefile

import "syscall"

// probeFlags make an open fail on a link and not block on a FIFO, either swapped in after a path was checked
const probeFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
