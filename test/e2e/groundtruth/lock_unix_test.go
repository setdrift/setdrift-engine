//go:build unix

// checks gt_locked gives its lock back however the command under it ends, and never gives back one another holds

package groundtruth_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// check the lock is given back when the command succeeds, fails, exits, stops on an error or sets an EXIT trap of its own,
// and that a lock another holds gives back 2 and stays
func TestLockGivenBackOnEveryEnd(t *testing.T) {
	for _, c := range []struct{ name, cmd, want string }{
		{"a command that succeeds", "true", "rc=0"},
		{"one that fails", "false", "rc=1"},
		{"one that exits", "shop_exit", "rc=7"},
		{"an arithmetic error", "shop_arith", "rc=1"},
		{"an unset variable", "shop_unset", "rc="},
		{"one that sets its own EXIT trap", "shop_trap", "rc=4"},
	} {
		out, _ := vcpuRun(t, "[]", `shop_exit() { exit 7; }
shop_arith() { local v='1 +'; echo $((v)); }
shop_unset() { echo "$shop_missing"; }
shop_trap() { trap 'echo own' EXIT; return 4; }
rc=0; gt_locked "$gt_work/L" `+c.cmd+` 2>/dev/null || rc=$?
echo "rc=$rc"
[[ -d $gt_work/L ]] && echo LEFT
true`)
		// an unset variable stops bash 3.2 and 5 with 127 or 1, so any status but 0 will do for it
		if c.want == "rc=" {
			if !strings.Contains(out, "rc=") || strings.Contains(out, "rc=0\n") || strings.Contains(out, "LEFT") {
				t.Errorf("%s: want a failure with the lock given back:\n%s", c.name, out)
			}
			continue
		}
		if !strings.Contains(out, c.want+"\n") || strings.Contains(out, "LEFT") {
			t.Errorf("%s: want %s with the lock given back:\n%s", c.name, c.want, out)
		}
	}
	out, _ := vcpuRun(t, "[]", `mkdir "$gt_work/L"
rc=0; gt_locked "$gt_work/L" echo RAN || rc=$?
echo "rc=$rc"
[[ -d $gt_work/L ]] && echo KEPT
true`)
	if !strings.Contains(out, "rc=2\n") || !strings.Contains(out, "KEPT") || strings.Contains(out, "RAN") {
		t.Errorf("a lock another holds: want 2, the command not run and the lock kept:\n%s", out)
	}
}

// check the lock is given back when a ctrl-c, a TERM or a HUP reaches the run's process group mid-command,
// and when a TERM stops the caller alone, once the command ends
func TestLockGivenBackOnSignal(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("no jq")
	}
	for _, c := range []struct {
		name  string
		sig   syscall.Signal
		group bool
		cmd   string
	}{
		{"a ctrl-c", syscall.SIGINT, true, "sleep 4319"},
		{"a TERM", syscall.SIGTERM, true, "sleep 4319"},
		{"a HUP", syscall.SIGHUP, true, "sleep 4319"},
		{"a TERM to the caller alone", syscall.SIGTERM, false, "sleep 1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			lock := filepath.Join(dir, "L")
			cmd := exec.Command("bash", "-c", "set -uo pipefail\nsource ../e2e-lib.sh\nsource lib/kube.sh\ngt_locked \"$1\" "+c.cmd, "bash", lock)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			pgid := cmd.Process.Pid
			defer func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) }()
			if !within(10*time.Second, func() bool { _, err := os.Stat(lock); return err == nil }) {
				t.Fatal("the lock was never taken")
			}
			target := pgid
			if c.group {
				target = -pgid
			}
			if err := syscall.Kill(target, c.sig); err != nil {
				t.Fatal(err)
			}
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the run didnt stop")
			}
			if !within(10*time.Second, func() bool { _, err := os.Stat(lock); return os.IsNotExist(err) }) {
				t.Errorf("%s left the lock behind", c.name)
			}
		})
	}
}

// within takes a wait and a check, and gives back whether the check passed before the wait was over
func within(wait time.Duration, ok func() bool) bool {
	for end := time.Now().Add(wait); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if ok() {
			return true
		}
	}
	return ok()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
