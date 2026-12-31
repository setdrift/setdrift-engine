// tests the CPU clocks and the growth ratio the linear-time tests rely on

package cputime

import (
	"testing"
	"time"
)

// sink keeps the busy loops from being optimized away
var sink uint64

// spin does n steps of work
func spin(n int) {
	x := sink
	for i := range n {
		x = x*6364136223846793005 + uint64(i)
	}
	sink = x
}

// check that Thread counts the work done and not a sleep, where the system has a thread clock
func TestThreadCountsWorkNotSleep(t *testing.T) {
	if _, ok := threadNow(); !ok {
		t.Skip("no thread clock here, Thread gives wall time")
	}
	slept := Thread(func() { time.Sleep(200 * time.Millisecond) })
	worked := Thread(func() { spin(50_000_000) })
	if worked <= 0 {
		t.Errorf("work took %v of CPU, want more than none", worked)
	}
	// a sleep takes almost no CPU, a tenth of it is far over what waking up costs
	if slept > 20*time.Millisecond {
		t.Errorf("a 200ms sleep took %v of CPU, want almost none", slept)
	}
}

// check that Process counts CPU the process spends, rising with work
func TestProcessRises(t *testing.T) {
	if _, ok := processNow(); !ok {
		t.Skip("no process CPU count here")
	}
	before := Process()
	spin(50_000_000)
	if after := Process(); after <= before {
		t.Errorf("process CPU went from %v to %v over work", before, after)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
