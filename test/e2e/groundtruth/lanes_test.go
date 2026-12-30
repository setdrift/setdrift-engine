// checks that the run's cleanup stops every lane and what each lane started before it returns, without a cluster or a cloud

package groundtruth_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLanesStopOnTerm starts a script that runs two lanes, each with a worker and a sleep of its own, sends TERM to the script,
// and checks nothing it started is still running once it exits, and that it exited with TERM's status
func TestLanesStopOnTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	lib, err := filepath.Abs("../e2e-lib.sh")
	if err != nil {
		t.Fatal(err)
	}
	lanes, err := filepath.Abs("lib/lanes.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	// the sleeps last a number of seconds no other process sleeps, the fraction this test process's id and the time, so pgrep finds only this run's
	// a fixed number let two runs at once, two worktrees or go test -count, find or kill each other's sleeps
	marker := fmt.Sprintf("4747.%d%d", os.Getpid(), time.Now().UnixNano()%1_000_000)
	// only matches those sleeps alone, anchored at both ends, so a marker that starts with this one isnt matched
	only := "^sleep " + regexp.QuoteMeta(marker) + "$"
	script := filepath.Join(dir, "run.sh")
	src := `set -euo pipefail
source ` + lib + `
source ` + lanes + `
lane() { (sleep ` + marker + `) & sleep ` + marker + `; wait; }
cleanup() {
  local rc=$?
  rc=$(e2e_rc "$rc")
  e2e_cleanup_begins 2>/dev/null
  gt_lanes_stop || rc=1
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 143' TERM
gt_lane_start ` + dir + `/a.log lane
gt_lane_start ` + dir + `/b.log lane
sleep 1
touch ` + ready + `
gt_lanes_wait
e2e_done=1
`
	if err := os.WriteFile(script, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", script)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("pkill", "-f", only).Run() })
	// a long wait, a passing test never waits it out, a busy machine can hold the lanes' start for seconds
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lanes never started")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if out, _ := exec.Command("pgrep", "-f", only).Output(); len(strings.Fields(string(out))) < 4 {
		t.Fatalf("want 4 sleeps running before the TERM, got %q", out)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	err = cmd.Wait()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 143 {
		t.Errorf("the script exited %v, want 143", err)
	}
	if out, _ := exec.Command("pgrep", "-f", only).Output(); len(strings.TrimSpace(string(out))) > 0 {
		t.Errorf("processes left running after the cleanup: %s", out)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
