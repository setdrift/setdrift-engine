// tests that the guards fire, so a guard can't pass the regression it is there for

package testguard

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// check that a guard cancels its context once the heap grows past its ceiling
func TestGuardCancels(t *testing.T) {
	g := Start(8<<20, time.Minute, false)
	var hold [][]byte
	for g.Ctx.Err() == nil && len(hold) < 64 {
		hold = append(hold, make([]byte, 1<<20))
		time.Sleep(3 * time.Millisecond)
	}
	if g.Ctx.Err() == nil {
		t.Fatalf("64 MiB held, the guard didn't cancel at 8 MiB")
	}
	var quiet testing.T
	_ = g.Stop(&quiet)
	if !quiet.Failed() {
		t.Error("the guard crossed its ceiling and didn't fail the test")
	}
	_ = hold
}

// check that a guard fails a test that runs out its time
func TestGuardTimesOut(t *testing.T) {
	g := Start(1<<30, 20*time.Millisecond, false)
	<-g.Ctx.Done()
	var quiet testing.T
	_ = g.Stop(&quiet)
	if !quiet.Failed() {
		t.Error("the guard ran out its time and didn't fail the test")
	}
}

// TestMain runs the tests as usual, or, in the child TestMainCeiling starts, under a 64 MiB process ceiling while it allocates past it
func TestMain(m *testing.M) {
	if os.Getenv("TESTGUARD_CHILD") == "" {
		os.Exit(m.Run())
	}
	go func() {
		var hold [][]byte
		for range 256 {
			hold = append(hold, make([]byte, 1<<20))
			time.Sleep(time.Millisecond)
		}
		_ = hold
	}()
	Main(m, 64<<20)
}

// check that Main ends a test binary that maps past its ceiling, with a message that says so, in a child process so the panic is its own
func TestMainCeiling(t *testing.T) {
	if os.Getenv("TESTGUARD_CHILD") != "" {
		time.Sleep(5 * time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestMainCeiling$")
	cmd.Env = append(os.Environ(), "TESTGUARD_CHILD=1")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "past their 64 MiB ceiling") {
		t.Fatalf("the child exited %v: %s", err, out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
