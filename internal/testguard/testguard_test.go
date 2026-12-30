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
	g := Start(8<<20, time.Minute)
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
	g := Start(1<<30, 20*time.Millisecond)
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

// check that a time limit is scaled for the race detector and coverage, and left as it is in a plain run, so a slow mode never fails a test a plain run passes
func TestWithinScales(t *testing.T) {
	want := time.Duration(1)
	if race {
		want *= 10
	}
	if testing.CoverMode() != "" {
		want *= 2
	}
	if got := Within(3 * time.Second); got != want*3*time.Second {
		t.Errorf("Within(3s) = %s, want %s", got, want*3*time.Second)
	}
	// a guard's own time is scaled too, its deadline read against a time taken before it started, so a slow machine can only lengthen what the test sees
	before := time.Now()
	g := Start(1<<30, 20*time.Millisecond)
	deadline, _ := g.Ctx.Deadline()
	var quiet testing.T
	g.cancel()
	_ = g.Stop(&quiet)
	if given := deadline.Sub(before); given < want*20*time.Millisecond {
		t.Errorf("the guard's time wasnt scaled, it was given %s, want at least %s", given, want*20*time.Millisecond)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
