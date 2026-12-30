// Package memlimit sets the Go runtime's soft memory limit from the container's memory limit, which the chart passes through the downward API
// with it the GC runs harder as the heap nears the limit, rather than letting garbage grow to twice the live heap and the kernel OOMKill the container
package memlimit

import (
	"runtime/debug"
	"strconv"
	"strings"
)

// Env is the variable the chart fills with the container's memory limit in bytes, from resourceFieldRef limits.memory
// a container with no memory limit gets the node's allocatable memory there, so its soft limit is 90% of the node's
const Env = "MEMORY_LIMIT"

// Set takes getenv, like os.Getenv, and sets the soft limit to 90% of the container's limit, the rest left for what the runtime doesnt count
// a GOMEMLIMIT someone set wins, and a limit that isnt a positive number of bytes sets nothing; it gives back the soft limit set, 0 for none
func Set(getenv func(string) string) int64 {
	if getenv("GOMEMLIMIT") != "" {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(getenv(Env)), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	soft := n - n/10
	debug.SetMemoryLimit(soft)
	return soft
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
