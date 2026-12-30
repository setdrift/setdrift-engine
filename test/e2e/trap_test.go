// Package e2e checks the exit status of the e2e scripts in this folder, without a cluster or a cloud
package e2e

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// TestCleanupKeepsStatus runs a script under /bin/bash, bash 3.2 on macOS, that sets an EXIT trap the way the e2e scripts do,
// and checks a crash exits non-zero, since bash 3.2 starts the trap with status 0 when set -u stops a script under set -e
func TestCleanupKeepsStatus(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the e2e scripts run on macOS and Linux")
	}
	if _, err := os.Stat("/bin/bash"); err != nil {
		t.Skip("no /bin/bash")
	}
	lib, err := filepath.Abs("e2e-lib.sh")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		body string
		want int
	}{
		{"an unset variable", `echo "$shop_missing"`, 1},
		{"an unset variable in a function", `checkout() { echo "$shop_missing"; }; checkout`, 1},
		{"a failed command", `false`, 1},
		{"an exit of its own", `exit 3`, 3},
		{"a run that reaches its end", `echo shop`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			script := filepath.Join(t.TempDir(), "run.sh")
			src := "set -euo pipefail\n" +
				"source " + lib + "\n" +
				"cleanup() {\n  local rc=$?\n  rc=$(e2e_rc \"$rc\")\n  exit \"$rc\"\n}\n" +
				"trap cleanup EXIT\n" +
				c.body + "\n" +
				"e2e_done=1\n"
			if err := os.WriteFile(script, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("/bin/bash", script).CombinedOutput()
			got := 0
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				got = exit.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("exit status %d, want %d\n%s", got, c.want, out)
			}
		})
	}
}

// TestTrapScriptsUseCleanupPattern checks every script here that sets an EXIT trap exits through e2e_rc and marks its end with e2e_done=1
func TestTrapScriptsUseCleanupPattern(t *testing.T) {
	trap := regexp.MustCompile(`(?m)^\s*(trap [^-].* EXIT|e2e_traps )`)
	files, err := filepath.Glob("*.sh")
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob("*/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range append(files, more...) {
		if f == "e2e-lib.sh" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !trap.MatchString(s) {
			continue
		}
		if !strings.Contains(s, `rc=$(e2e_rc "$rc")`) {
			t.Errorf("%s sets an EXIT trap whose cleanup doesnt pass its status through e2e_rc", f)
		}
		if !regexp.MustCompile(`(?m)^e2e_done=1$`).MatchString(s) {
			t.Errorf("%s sets an EXIT trap but doesnt end with e2e_done=1", f)
		}
	}
}

// TestTrapScriptsIgnoreSignalsInCleanup checks every run script here sets its EXIT trap through e2e_traps, whose trap ignores INT and TERM
// from its first line, and never sets INT or TERM back to their default, so no signal can stop a cleanup before or during its deletes
// the *-test.sh files are left out, their traps only remove a scratch folder
func TestTrapScriptsIgnoreSignalsInCleanup(t *testing.T) {
	raw := regexp.MustCompile(`(?m)^\s*trap +[^-].* EXIT\b`)
	reset := regexp.MustCompile(`(?m)^\s*trap +- +[^\n#]*\b(INT|TERM)\b`)
	for _, f := range scripts(t) {
		if f == "e2e-lib.sh" || strings.HasSuffix(f, "-test.sh") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := raw.FindString(string(b)); m != "" {
			t.Errorf("%s sets an EXIT trap of its own, %q, use e2e_traps so a signal cant stop its cleanup", f, strings.TrimSpace(m))
		}
		if m := reset.FindString(string(b)); m != "" {
			t.Errorf("%s sets a signal back to its default, %q, so a second ctrl-c could stop its cleanup, use e2e_cleanup_begins", f, strings.TrimSpace(m))
		}
	}
}

// TestTrapRulesCatchRawTraps checks the two rules above on the shapes they must refuse and the ones they must let through
func TestTrapRulesCatchRawTraps(t *testing.T) {
	raw := regexp.MustCompile(`(?m)^\s*trap +[^-].* EXIT\b`)
	reset := regexp.MustCompile(`(?m)^\s*trap +- +[^\n#]*\b(INT|TERM)\b`)
	for _, c := range []struct {
		src       string
		raw, rest bool
	}{
		{"trap cleanup EXIT", true, false},
		{"  trap cleanup EXIT INT TERM", true, false},
		{"trap 'rm -rf \"$work\"' EXIT", true, false},
		{"  trap - EXIT INT TERM", false, true},
		{"trap - INT", false, true},
		{"e2e_traps cleanup", false, false},
		{"  trap - EXIT", false, false},
		{"  trap '' INT TERM", false, false},
	} {
		if got := raw.MatchString(c.src); got != c.raw {
			t.Errorf("raw EXIT rule on %q: %v, want %v", c.src, got, c.raw)
		}
		if got := reset.MatchString(c.src); got != c.rest {
			t.Errorf("signal reset rule on %q: %v, want %v", c.src, got, c.rest)
		}
	}
}

// TestCloudRunsBoundTheirCalls checks every run script here gives its cloud calls a deadline, since a shell function never reaches a child script,
// and that each script that makes or scales something billed checks its programs before it takes its lock, so a missing one costs nothing
// a run script is one that sets -e, the others are sourced by one and share its deadlines
func TestCloudRunsBoundTheirCalls(t *testing.T) {
	run := regexp.MustCompile(`(?m)^set -[a-z]*e`)
	bound := regexp.MustCompile(`(?m)^[ \t]*e2e_bound_clis [0-9]+$`)
	found := 0
	for _, f := range scripts(t) {
		s := read(t, f)
		if strings.HasSuffix(f, "-test.sh") || !run.MatchString(s) {
			continue
		}
		found++
		if !bound.MatchString(s) {
			t.Errorf("%s doesnt give its cloud calls a deadline with e2e_bound_clis", f)
		}
	}
	if found < 20 {
		t.Errorf("only %d run scripts found", found)
	}
	for _, f := range []string{"aks.sh", "gke.sh", "fixture.sh"} {
		s := read(t, f)
		tools := regexp.MustCompile(`(?m)^e2e_tools_ready .*\|\| exit 1$`).FindStringIndex(s)
		lock := regexp.MustCompile(`(?m)^e2e_lock `).FindStringIndex(s)
		switch {
		case tools == nil:
			t.Errorf("%s doesnt check its programs with e2e_tools_ready", f)
		case lock == nil || tools[0] > lock[0]:
			t.Errorf("%s checks its programs after it takes its lock, or takes none", f)
		}
	}
}

// TestNoCallGetsPastItsDeadline checks no script here makes a cloud call in a way the functions of e2e_bound_clis cant reach
func TestNoCallGetsPastItsDeadline(t *testing.T) {
	past := map[string]*regexp.Regexp{
		"command -v passes on the function, use type -P":             regexp.MustCompile(`command -v (kubectl|helm|az|aws|gcloud|eksctl)\b`),
		"command skips the function, use e2e_timed":                  regexp.MustCompile(`(?m)^\s*command (kubectl|helm|az|aws|gcloud|eksctl)\b[^&\n]*$`),
		"sh -c has no functions, give --request-timeout":             regexp.MustCompile(`sh -c .*kubectl( --context '\$context')?( -n \S+)? (get|logs|rollout|apply)\b`),
		"a background function call hides the program's id":          regexp.MustCompile(`(?m)^\s*(kubectl|helm|az|aws|gcloud|eksctl)\b.*[^&]&$`),
		"a binary run by its path has no deadline, use e2e_deadline": regexp.MustCompile(`(?m)^\s*(PATH=\S+ )?"\$(bin|helm3|helm4)" `),
		"a child bash has no functions, use e2e_bash":                regexp.MustCompile(`\bbash -e "\$`),
	}
	for _, f := range scripts(t) {
		if strings.HasSuffix(f, "-test.sh") {
			continue
		}
		s := read(t, f)
		for why, re := range past {
			if m := re.FindString(s); m != "" {
				t.Errorf("%s: %q, %s", f, strings.TrimSpace(m), why)
			}
		}
	}
}

// TestTrapScriptsMakeNothingBeforeTheirTrap checks no run script makes a temporary file or folder before its trap is set, which a stop there would leave
func TestTrapScriptsMakeNothingBeforeTheirTrap(t *testing.T) {
	trap := regexp.MustCompile(`(?m)^e2e_traps `)
	temp := regexp.MustCompile(`(?m)^[a-z_]+=\$\(mktemp\b`)
	for _, f := range scripts(t) {
		if strings.HasSuffix(f, "-test.sh") {
			continue
		}
		s := read(t, f)
		set, made := trap.FindStringIndex(s), temp.FindStringIndex(s)
		if set != nil && made != nil && made[0] < set[0] {
			t.Errorf("%s makes a temporary file or folder before e2e_traps", f)
		}
	}
}

// read returns the content of a script
func read(t *testing.T, f string) string {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// scripts lists the shell scripts here and one folder down
func scripts(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.sh")
	if err != nil {
		t.Fatal(err)
	}
	more, err := filepath.Glob("*/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	return append(files, more...)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
