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
		if f == "e2e-lib.sh" || strings.HasSuffix(f, "-test.sh") || ownTraps[f] {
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
// a run script is one that sets -e, the others are sourced by one and share its deadlines, and it bounds its calls before its first top-level one
func TestCloudRunsBoundTheirCalls(t *testing.T) {
	found := 0
	for _, f := range scripts(t) {
		s := read(t, f)
		if strings.HasSuffix(f, "-test.sh") || ownTraps[f] || !runScript.MatchString(s) {
			continue
		}
		found++
		b := boundCall.FindStringIndex(s)
		if b == nil {
			t.Errorf("%s doesnt give its cloud calls a deadline with e2e_bound_clis", f)
			continue
		}
		if c := callBefore(s[:b[0]]); c != "" {
			t.Errorf("%s calls %q before e2e_bound_clis", f, c)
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

// ownTraps are the run scripts that keep their own traps and deadlines, which these rules don't hold yet
// groundtruth/run.sh stops its lanes by process group and bounds its kubectl calls with --request-timeout, a follow-up moves it to
// e2e_traps and e2e_bound_clis
var ownTraps = map[string]bool{"groundtruth/run.sh": true}

// runScript finds a script that sets -e, in any of its spellings
var runScript = regexp.MustCompile(`(?m)^set +(-[A-Za-z]*e|.*-o +errexit\b)`)

// boundCall finds the e2e_bound_clis call of a run script
var boundCall = regexp.MustCompile(`(?m)^[ \t]*e2e_bound_clis [0-9]+$`)

// topCall finds a cloud CLI, kubectl or helm call on a line, alone, in a command substitution or after a bang or an if
var topCall = regexp.MustCompile(`^\s*(if !? *|! *|[a-zA-Z_]+=|[A-Z_]+=\S* +)*(.*\$\()?(kubectl|helm|az|aws|gcloud|eksctl)( .*)?$`)

// callBefore takes the part of a script before its e2e_bound_clis and returns its first call that runs there, outside any function body
func callBefore(s string) string {
	inFunc := false
	for _, line := range strings.Split(s, "\n") {
		switch {
		case inFunc:
			inFunc = line != "}" && line != ")"
		case regexp.MustCompile(`^[a-z_0-9]+\(\) *[{(] *$`).MatchString(line):
			inFunc = true
		case regexp.MustCompile(`^[a-z_0-9]+\(\) *[{(]`).MatchString(line), strings.HasPrefix(strings.TrimSpace(line), "#"):
		case topCall.MatchString(line):
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// clis is a cloud CLI, kubectl or helm
const clis = `\b(kubectl|helm|az|aws|gcloud|eksctl)\b`

// TestRunRulesFindRunScripts checks the rules above on the shapes they must find and the ones they must let through
func TestRunRulesFindRunScripts(t *testing.T) {
	for _, c := range []struct {
		src      string
		run, top bool
	}{
		{"set -euo pipefail", true, false},
		{"set -Eeuo pipefail", true, false},
		{"set -o errexit", true, false},
		{"set -o nounset -o errexit", true, false},
		{"set -u", false, false},
		{"gcloud info", false, true},
		{"x=$(gcloud info --format=json)", false, true},
		{"if ! az account show >/dev/null; then", false, true},
		{"PATH=$(gcloud info --format='value(installation.sdk_root)')/bin:$PATH", false, true},
		{"aws() { e2e_timed aws \"$@\"; }", false, false},
		{"  kubectl get nodes", false, true},
		{"k() {\n  kubectl get nodes\n}", false, false},
		{"# gcloud info, see below", false, false},
		{"e2e_tools_ready az jq kubectl helm || exit 1", false, false},
	} {
		if got := runScript.MatchString(c.src); got != c.run {
			t.Errorf("run script rule on %q: %v, want %v", c.src, got, c.run)
		}
		if got := callBefore(c.src) != ""; got != c.top {
			t.Errorf("top-level call rule on %q: %v, want %v", c.src, got, c.top)
		}
	}
}

// TestNoCallGetsPastItsDeadline checks no script here makes a cloud call in a way the functions of e2e_bound_clis cant reach
func TestNoCallGetsPastItsDeadline(t *testing.T) {
	past := map[string]*regexp.Regexp{
		"command -v passes on the function, use type -P":             regexp.MustCompile(`command -v (kubectl|helm|az|aws|gcloud|eksctl)\b`),
		"command skips the function, use e2e_timed":                  regexp.MustCompile(`(?m)^\s*command (kubectl|helm|az|aws|gcloud|eksctl)\b[^&\n]*$`),
		"a background function call hides the program's id":          regexp.MustCompile(`(?m)^\s*(kubectl|helm|az|aws|gcloud|eksctl)\b.*[^&]&$`),
		"a binary run by its path has no deadline, use e2e_deadline": regexp.MustCompile(`(?m)^\s*(PATH=\S+ )?"\$(bin|helm3|helm4)" `),
		"a child bash has no functions, use e2e_bash":                regexp.MustCompile(`\bbash -e "\$`),
		"a program runner has no functions, use e2e_timed":           regexp.MustCompile(`\b(env|xargs|exec|nohup|setsid|time|watch|timeout|gtimeout)( +-\S+| +[A-Z_]+=\S*)* +"?` + clis),
		"nohup's child has no functions, use e2e_bash":               regexp.MustCompile(`\bnohup +(ba)?sh\b`),
		"a program found by its path has no deadline, use e2e_timed": regexp.MustCompile(`\$\((type -P|which) ` + clis + `\)`),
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
		for _, m := range shellBodies(s) {
			if unbounded(m) {
				t.Errorf("%s: %q, sh -c has no functions, give its call a timeout of its own or use e2e_bash", f, strings.TrimSpace(m))
			}
		}
	}
}

// shellC finds sh -c or bash -c, with any flags before the -c
var shellC = regexp.MustCompile(`\b(ba)?sh( +-[A-Za-z]+| +pipefail)* +-c +`)

// shellBodies takes a script and returns the script each sh -c or bash -c runs, to its closing quote, which can span lines
func shellBodies(s string) []string {
	var out []string
	for _, loc := range shellC.FindAllStringIndex(s, -1) {
		rest := s[loc[1]:]
		end := strings.IndexByte(rest, '\n')
		if end < 0 {
			end = len(rest)
		}
		if rest != "" && (rest[0] == '\'' || rest[0] == '"') {
			if i := closing(rest); i > 0 {
				end = i
			}
		}
		out = append(out, rest[:end])
	}
	return out
}

// closing takes text that starts with a quote and returns the index of the quote that closes it, a double quote skipping escaped ones
func closing(s string) int {
	q := s[0]
	for i := 1; i < len(s); i++ {
		if q == '"' && s[i] == '\\' {
			i++
			continue
		}
		if s[i] == q {
			return i
		}
	}
	return -1
}

// unbounded takes what a sh -c runs and succeeds when it calls a cloud CLI, kubectl or helm with no timeout of its own
// a kubectl call is bounded by --request-timeout, an aws call by --cli-read-timeout, and anything by a timeout in front of it
func unbounded(body string) bool {
	for _, call := range regexp.MustCompile(clis+`[^|;&\n]*`).FindAllString(body, -1) {
		if regexp.MustCompile(`--request-timeout|--cli-read-timeout`).MatchString(call) {
			continue
		}
		if regexp.MustCompile(`^(kubectl|helm|az|aws|gcloud|eksctl)\b`).MatchString(call) {
			return true
		}
	}
	return false
}

// TestShellCRuleFindsUnboundedCalls checks the sh -c rule on the shapes it must refuse and the ones it must let through
func TestShellCRuleFindsUnboundedCalls(t *testing.T) {
	for _, c := range []struct {
		src  string
		want bool
	}{
		{`until_ok 120 sh -c "kubectl get pod shop"`, true},
		{`bash -euo pipefail -c "kubectl get pod shop"`, true},
		{"nohup bash -c '\n  s=$(aws cloudformation describe-stacks)\n' _ x", true},
		{`sh -c "kubectl --request-timeout=60s get pod shop | grep -q Running"`, false},
		{`sh -c "sed s/a/b/ cart.yaml | kubectl --request-timeout=60s apply -f -"`, false},
		{`k -n shop exec db-0 -- sh -c "echo shop > /data/marker"`, false},
		{`sh -c 'sleep 10; nc -w 5 -z dns.googleapis.com 443'`, false},
	} {
		got := false
		for _, m := range shellBodies(c.src) {
			got = got || unbounded(m)
		}
		if got != c.want {
			t.Errorf("sh -c rule on %q: %v, want %v", c.src, got, c.want)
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
