// checks what Of counts

package cputime

import (
	"runtime"
	"testing"
	"time"
)

// check that waiting isnt counted and working is, and that the processors are set back
func TestOf(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("wall time there")
	}
	procs := runtime.GOMAXPROCS(0)
	if waited := Of(func() { time.Sleep(500 * time.Millisecond) }); waited > 250*time.Millisecond {
		t.Errorf("500ms asleep counted as %s", waited)
	}
	worked := Of(func() {
		for end := used() + 50*time.Millisecond; used() < end; {
		}
	})
	if worked < 50*time.Millisecond {
		t.Errorf("50ms of work counted as %s", worked)
	}
	if got := runtime.GOMAXPROCS(0); got != procs {
		t.Errorf("GOMAXPROCS left at %d, was %d", got, procs)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
