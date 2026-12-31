// Package e2e checks the exit status of the e2e scripts in this folder, without a cluster or a cloud
package e2e

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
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
	for _, f := range scripts(t) {
		if isLib(f) {
			continue
		}
		s := trapText(t, f, read(t, f))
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
		if isLib(f) || strings.HasSuffix(f, "-test.sh") || ownTraps[f] {
			continue
		}
		b := trapText(t, f, read(t, f))
		if m := raw.FindString(b); m != "" {
			t.Errorf("%s sets an EXIT trap of its own, %q, use e2e_traps so a signal cant stop its cleanup", f, strings.TrimSpace(m))
		}
		if m := reset.FindString(b); m != "" {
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
		if strings.HasSuffix(f, "-test.sh") || !runScript.MatchString(s) {
			continue
		}
		found++
		b := boundCall.FindStringIndex(s)
		if b == nil {
			t.Errorf("%s doesnt give its cloud calls a deadline with e2e_bound_clis", f)
			continue
		}
		if c := callBefore(f, s); c != "" {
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

// lockTraps are the EXIT traps of subshells, not a run's cleanup: gt_locked's, which gives a lock back, and gt_cap_guard's, which stops the reads
// a capture subshell started, each the one line of its library the trap rules let through, every other line of the library is held to them
var lockTraps = map[string]string{
	"groundtruth/lib/capture.sh": "  trap 'gt_cap_stop_children' EXIT\n",
	"groundtruth/lib/kube.sh":    `    trap 'rmdir "$gt_lock_held" 2>/dev/null || { say "FAILED: couldnt give the lock $gt_lock_held back"; exit 1; }' EXIT` + "\n",
}

// trapText returns a script's text for the trap rules, its lock trap taken out, and fails the test when the script no longer has it
func trapText(t *testing.T, f, s string) string {
	t.Helper()
	line, ok := lockTraps[f]
	if !ok {
		return s
	}
	if strings.Count(s, line) != 1 {
		t.Errorf("%s no longer has its one lock trap %q, update lockTraps", f, strings.TrimSpace(line))
	}
	return strings.Replace(s, line, "", 1)
}

// ownTraps are the run scripts that keep their own traps, which the trap rules don't hold yet, they still bind their CLIs with e2e_bound_clis
// groundtruth/run.sh stops its lanes by process group, and groundtruth/catalog/catalog.sh, its phase 0, reads catalogs through the same probes,
// a follow-up moves both to e2e_traps
// the guardrails setup scripts are the owner's, run by hand to set up a cloud's cost guard
var ownTraps = map[string]bool{
	"groundtruth/run.sh":             true,
	"groundtruth/catalog/catalog.sh": true,
	"guardrails/azure/setup.sh":      true,
	"guardrails/gcp/setup.sh":        true,
}

// runScript finds a script that sets -e, in any of its spellings
var runScript = regexp.MustCompile(`(?m)^set +(-[A-Za-z]*e|.*-o +errexit\b)`)

// boundCall finds the e2e_bound_clis call of a run script
var boundCall = regexp.MustCompile(`(?m)^[ \t]*e2e_bound_clis [0-9]+$`)

// callBefore takes a script and returns the first cloud CLI call it makes outside any function before its first e2e_bound_clis, in any form
// and in any child shell, or the whole script's first when it makes none
func callBefore(name, src string) string {
	s, err := dirScan()
	if err != nil {
		return err.Error()
	}
	calls, _, err := s.src(name, src)
	if err != nil {
		return err.Error()
	}
	bounds, err := s.bounds(name, src)
	if err != nil {
		return err.Error()
	}
	for _, c := range calls {
		if c.Func == "" && (len(bounds) == 0 || c.Offset < bounds[0]) && (c.Dynamic == "" || allowed(c) == "") {
			return c.Word + " " + c.Src
		}
	}
	return ""
}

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
		{"  k() {\n    kubectl get nodes\n  }", false, false},
		{"function k {\n  kubectl get nodes\n}", false, false},
		{"function k() {\n  kubectl get nodes\n}", false, false},
		{"function k { kubectl get nodes; }\ngcloud info", false, true},
		{"  k() {\n    kubectl get nodes\n  }\nkubectl get ns", false, true},
		{"cat <<EOF\nkubectl get nodes, run it by hand\nEOF", false, false},
		{"cat <<'EOF'\nkubectl get nodes\nEOF\naz account show", false, true},
		{"cat <<-EOF\n\tkubectl get nodes\n\tEOF\n", false, false},
		{"kubectl apply -f - <<EOF\nkind: Namespace\nEOF", false, true},
		{"mask=$((1 << bits))\nkubectl get ns", false, true},
		{"(( n = 1 << bits ))\nkubectl get ns", false, true},
		{"read -r a <<<word\nkubectl get ns", false, true},
		{"k() {\n  kubectl get nodes\n} >/dev/null\nkubectl get ns", false, true},
		{"k() {\n  kubectl get nodes\n}  # end\nkubectl get ns", false, true},
		{"k() {\n  kubectl get nodes\n} 2>&1\n", false, false},
		{"time kubectl get ns", false, true},
		{"/usr/local/bin/kubectl get ns", false, true},
		{"x=1 kubectl get ns", false, true},
		{"exec\tkubectl get ns", false, true},
		{"sh -c 'kubectl get ns'", false, true},
		{"echo \"kubectl get ns\" | bash", false, true},
	} {
		if got := runScript.MatchString(c.src); got != c.run {
			t.Errorf("run script rule on %q: %v, want %v", c.src, got, c.run)
		}
		if got := callBefore("row.sh", c.src) != ""; got != c.top {
			t.Errorf("top-level call rule on %q: %v, want %v", c.src, got, c.top)
		}
	}
}

// TestNoCallGetsPastItsDeadline checks no script here makes a cloud call in a way the functions of e2e_bound_clis cant reach, by the calls
// cliScan lists, see guarded, and uses no command -v of a CLI, which finds the function
func TestNoCallGetsPastItsDeadline(t *testing.T) {
	s := testScan(t)
	total := 0
	for _, f := range scripts(t) {
		if strings.HasSuffix(f, "-test.sh") {
			continue
		}
		calls, looks, err := s.file(f)
		if err != nil {
			t.Fatal(err)
		}
		total += len(calls)
		for _, c := range calls {
			if why := guarded(c); why != "" {
				t.Errorf("%s:%d: %s, %s", f, c.Line, strings.TrimSpace(c.Word+" "+c.Src), why)
			}
		}
		for _, l := range looks {
			if why := lookupRule(l); why != "" {
				t.Errorf("%s:%d: %s %s, %s", f, l.Line, l.How, l.Name, why)
			}
		}
	}
	// the scan reads every script, so a scan that finds few calls has stopped reading them
	if total < 300 {
		t.Errorf("only %d cloud CLI calls found in the scripts", total)
	}
}

// boundCLIs are the CLIs e2e_bound_clis gives a function of their name
var boundCLIs = []string{"kubectl", "helm", "az", "aws", "gcloud", "eksctl"}

// guarded takes a call and returns why it gets past the function e2e_bound_clis gave its CLI, empty when it doesnt:
// in a child shell with none of the script's functions, unless timeout, gtimeout or its own flag bounds it, and in the script's shell,
// run by its path, by a runner, by eval, by command outside the background, or a function call in the background, which hides the program's id,
// unless e2e_timed or e2e_deadline runs it, and a command word that cant be read but could be a CLI
func guarded(c cliCall) string {
	if c.Name != "" && !slices.Contains(boundCLIs, c.Name) {
		return ""
	}
	// what runs the call in the shell it runs in is what is after the last shell
	in := c.Chain
	for i := len(c.Chain) - 1; i >= 0; i-- {
		if c.Chain[i].Kind == "shell" {
			in = c.Chain[i+1:]
			break
		}
	}
	for _, l := range in {
		if l.Kind == "guard" {
			return ""
		}
	}
	if c.Dynamic != "" {
		if allowed(c) != "" {
			return ""
		}
		return c.Dynamic + ", use e2e_timed or list the site in dynamicSites"
	}
	if c.Child != "" {
		for _, l := range in {
			if l.Kind == "bound" {
				return ""
			}
		}
		if c.Bounded {
			return ""
		}
		return c.Child + " has none of the script's functions, give its call a timeout of its own or use e2e_bash"
	}
	if c.ByPath {
		return "a program run by its path has no function, use e2e_timed"
	}
	for _, l := range in {
		switch l.Kind {
		case "runner", "bound", "eval":
			return l.Name + " runs the program, not its function, use e2e_timed"
		case "command":
			if c.Background && len(in) == 1 {
				return ""
			}
			return "command skips the function, use e2e_timed"
		}
	}
	if c.Background {
		return "a background function call hides the program's id, use command in front"
	}
	return c.Unbound
}

// dynamicSite is a command the scan cant read that the rules let through: the script it is in, the start of its words and why
type dynamicSite struct{ file, src, why string }

// dynamicSites are the only commands the scan cant read that the rules let through, each for its reason
var dynamicSites = []dynamicSite{
	{"*", `"$setdrift" `, "the setdrift binary under test, never a cloud CLI"},
	{"groundtruth/lib/*", `"$gt" `, "the ground-truth comparer binary the run builds, never a cloud CLI"},
	{"groundtruth/lib/capture.sh", `"$gt_redact" `, "the capture-redact binary the run builds, never a cloud CLI"},
	{"groundtruth/lib/capture.sh", `$GT_KNOWN_FD`, "eval closing the descriptor fake.sh hands the redactor, bash 3.2 has no exec {fd}<&-"},
	{"rescrub.sh", `"$tmp/capture-redact" `, "the capture-redact binary rescrub.sh builds from this checkout, never a cloud CLI"},
	{"groundtruth/lib/kube.sh", `"$fn" `, "a probe_ function of probe-<cloud>.sh, sourced the line before, scanned on its own"},
	{"*", `source "$E2E_STEPS"`, "a *-steps.sh of this folder, scanned on its own, sourced after e2e_bound_clis"},
	{"restore.sh", `$line`, "a RESTORE.md line eval runs in the script's shell, whose kubectl and helm are e2e_bound_clis's"},
	{"kind-restore-steps.sh", `$line`, "a RESTORE.md line eval runs in the script's shell, whose kubectl and helm are e2e_bound_clis's"},
	{"kind-dns-operators.sh", `$block`, "a RESTORE.md block, its bash -c run whole under e2e_timed"},
	{"sizing.sh", `$countcmd`, "the docs' count command from install.md, its bash -c run whole under e2e_timed"},
	{"drift-harness/drift-harness.sh", `$DH_FINDINGS_CMD `, "the owner's findings hook, a local program, never a cloud CLI"},
}

// allowed returns why dynamicSites lets a dynamic call through, empty when it doesnt
func allowed(c cliCall) string {
	for _, d := range dynamicSites {
		if ok, _ := filepath.Match(d.file, c.File); (ok || d.file == "*") && strings.HasPrefix(c.Src, d.src) {
			return d.why
		}
	}
	return ""
}

// lookupRule takes a lookup and returns why it is refused: command -v of a CLI finds its function, not its program
func lookupRule(l lookup) string {
	if strings.HasPrefix(l.How, "command") && slices.Contains(boundCLIs, l.Name) {
		return "command -v passes on the function, use type -P"
	}
	return ""
}

// flagged scans a script's text and returns the first reason guarded or lookupRule gives for it, empty when none does
func flagged(t *testing.T, src string) string {
	t.Helper()
	calls, looks, err := testScan(t).src("row.sh", src)
	if err != nil {
		t.Fatalf("%q doesnt parse: %v", src, err)
	}
	for _, c := range calls {
		if why := guarded(c); why != "" {
			return why
		}
	}
	for _, l := range looks {
		if why := lookupRule(l); why != "" {
			return why
		}
	}
	return ""
}

// TestPastRulesSkipProse checks the rules of TestNoCallGetsPastItsDeadline on comments and words, which they must let through,
// and on the calls they must still refuse, in the script's shell, by its path and in a sh -c
func TestPastRulesSkipProse(t *testing.T) {
	for _, c := range []struct {
		src  string
		want bool
	}{
		{"# wait some time aws needs", false},
		{"  # the first time kubectl connects", false},
		{"sleep 5 # wait some time aws needs", false},
		{`say "this exec kubectl runs later"`, false},
		{`echo "${#pods[@]} left" # time kubectl took`, false},
		{"exec kubectl get nodes", true},
		{"  time aws s3 ls", true},
		{"names | xargs kubectl delete", true},
		{"x=$(env KUBECONFIG=k kubectl get ns)", true},
		{"FOO=1 nohup gcloud info", true},
		{`echo "a # b"; time helm list`, true},
		{"{ time kubectl get ns; } 2>&1", true},
		{`find . -name '*.yaml' -exec kubectl apply -f {} \;`, true},
		{`find . -execdir helm lint {} +`, true},
		{"if false; then :; elif time aws s3 ls; then :; fi", true},
		{"out=`env kubectl get ns`", true},
		{"sudo -E env kubectl get ns", true},
		{"command time kubectl get ns", true},
		{"nice -n 5 helm list", true},
		{"stdbuf -oL kubectl get events -w", true},
		{"watch -n 5 kubectl get pods", true},
		{"cat names | xargs -I{} -P 4 kubectl delete pod {}", true},
		{"flock /tmp/shop.lock aws s3 sync . s3://shop", true},
		{"/usr/bin/env kubectl get ns", true},
		{"timeout -s KILL 30 gcloud info", true},
		{`eval "kubectl get ns"`, true},
		{"doas setsid -f eksctl get clusters", true},
		{"2>/dev/null nohup az account show", true},
		{"case $x in shop) time kubectl get ns ;; esac", true},
		{"diff <(sudo kubectl get ns) want", true},
		{"names | parallel kubectl delete pod", true},
		{"echo the first time kubectl ran", false},
		{"say \"run it with env when you need to\"", false},
		{"time make build", false},
		{"nohup ./deploy/helm/install.sh", false},
		{"env | grep KUBECONFIG", false},
		{"/usr/local/bin/kubectl get ns", true},
		{`"$dir/helm" list`, true},
		{"x=$(./bin/aws s3 ls)", true},
		{"if ~/google-cloud-sdk/bin/gcloud info; then :; fi", true},
		{"cat deploy/helm/values.yaml", false},
		{"./deploy/helm/install.sh", false},
		{"kubectl get ns", false},
		{"e2e_timed 30 /usr/local/bin/kubectl get ns", false},
		{`until_ok 120 sh -c "kubectl get pod shop"`, true},
		{`bash -euo pipefail -c "kubectl get pod shop"`, true},
		{"nohup bash -c '\n  s=$(aws cloudformation describe-stacks)\n' _ x", true},
		{`sh -c "kubectl --request-timeout=60s get pod shop | grep -q Running"`, false},
		{`sh -c "sed s/a/b/ cart.yaml | kubectl --request-timeout=60s apply -f -"`, false},
		{`k -n shop exec db-0 -- sh -c "echo shop > /data/marker"`, false},
		{`sh -c 'sleep 10; nc -w 5 -z dns.googleapis.com 443'`, false},
		{`sh -c "cat deploy/helm/values.yaml | grep shop"`, false},
		{`sh -c "ls /etc/kubectl"`, false},
		{`sh -c "echo the aws region is set"`, false},
		{`sh -c "timeout 30 kubectl get pod shop"`, false},
		{`sh -c "echo shop # kubectl get pod shop"`, false},
		{`sh -c "cat cart.yaml | kubectl apply -f -"`, true},
		{`sh -c "set -e; aws s3 ls"`, true},
		{`sh -c "x=\$(gcloud info)"`, true},
		{`sh -c "if ! az account show; then exit 1; fi"`, true},
		{`sh -c "KUBECONFIG=/tmp/k kubectl get ns"`, true},
		{`sh -c "true && helm list"`, true},
		{`sh -c "exec kubectl get ns"`, true},
		{`sh -c "env KUBECONFIG=k kubectl get ns"`, true},
		{`sh -c "cat names | xargs kubectl delete pod"`, true},
		{`sh -c "nohup aws s3 sync . s3://shop &"`, true},
		{`sh -c "time kubectl get ns"`, true},
		{`sh -c "command kubectl get ns"`, true},
		{`sh -c "nice -n 5 helm list"`, true},
		{`sh -c "{ kubectl get ns; }"`, true},
		// a backtick in the double quotes runs in the script's shell, with its function, before sh starts, an escaped one runs in sh
		{"sh -c \"x=\\`gcloud info\\`\"", true},
		{"sh -c \"x=`gcloud info`\"", false},
		{`sh -c "if true; then :; elif kubectl get ns; then :; fi"`, true},
		{`sh -c "find . -exec kubectl apply -f {} \\;"`, true},
		{`sh -c "sudo -E env kubectl get ns"`, true},
		{`sh -c "/usr/local/bin/kubectl get ns"`, true},
		{`sh -c "eval kubectl get ns"`, true},
		{`sh -c "2>/dev/null kubectl get ns"`, true},
		{`sh -c "env timeout 30 kubectl get ns"`, false},
		{`sh -c "timeout -s KILL 30 env kubectl get ns"`, false},
		{`sh -c "nohup kubectl --request-timeout=60s get ns"`, false},
		{`sh -c "./deploy/helm/install.sh"`, false},
	} {
		if got := flagged(t, c.src) != ""; got != c.want {
			t.Errorf("past rules on %q: %v, want %v", c.src, got, c.want)
		}
	}
}

// reviewRows are the shapes the seventh review found the regex rules missed or refused wrongly, each one they got wrong
var reviewRows = []struct {
	src  string
	want bool
}{
	// a shell's flags in any combination, long flags, other shells and $SHELL
	{`bash -lc "kubectl get ns"`, true},
	{`bash -ec 'aws s3 ls'`, true},
	{`sh -xc "gcloud info"`, true},
	{`bash --norc -c "helm list"`, true},
	{`dash -c "az account show"`, true},
	{`zsh -c "eksctl get clusters"`, true},
	{`"$SHELL" -c "kubectl get ns"`, true},
	// a shell that reads its script on stdin, or from a <(...)
	{"bash <<EOF\nkubectl get ns\nEOF", true},
	{"bash -s <<'EOF'\naws s3 ls\nEOF", true},
	{`echo "kubectl get ns" | bash`, true},
	{`printf '%s\n' "gcloud info" | bash -s`, true},
	{`bash <(echo "helm list")`, true},
	{"cat <<EOF | sh\naz account show\nEOF", true},
	// a tab after exec
	{"exec\tkubectl get ns", true},
	// in a pod, not here
	{`kubectl exec db-0 -- sh -c "aws s3 ls"`, false},
	{`kubectl -n shop exec -it db-0 -- bash -c "kubectl get ns"`, false},
	{`k -n shop exec db-0 -- sh -c "gcloud info"`, false},
	{`docker exec kind-control-plane sh -c "kubectl get ns"`, false},
	// a flag of xargs that takes no value, and a command after it that isnt a CLI
	{"names | xargs -r echo kubectl", false},
	{"names | xargs -I{} echo kubectl {}", false},
	// prose in quotes after ; ( or do, and a quoted heredoc that only prints, the timeout, xargs -n, nice, $(command -v ...), \kubectl and
	// x=1 kubectl forms are in launchCells
	{`echo "wait; time kubectl is slow"`, false},
	{`say "(env kubectl) runs later"`, false},
	{`say "then do exec aws s3 ls by hand"`, false},
	{`say "one; sh -c 'kubectl get ns' runs in sh"`, false},
	{"cat <<'EOF'\nsh -c \"kubectl get ns\"\nEOF", false},
}

// TestScanFixesReviewRows checks the rules on reviewRows
func TestScanFixesReviewRows(t *testing.T) {
	for _, c := range reviewRows {
		if got := flagged(t, c.src); (got != "") != c.want {
			t.Errorf("rules on %q: %q, want refused %v", c.src, got, c.want)
		}
	}
}

// failClosedRows are the eighth review's probes, each a command the scan couldnt read or a runner it couldnt parse and so skipped, which the
// rules must now refuse, and the shapes near them they must still let through
var failClosedRows = []struct {
	src  string
	want bool
}{
	// a command word that isnt a literal
	{`cmd="aws s3 ls"; $cmd`, true},
	{`"${cmd[@]}"`, true},
	{`cmd=(aws s3 ls); "${cmd[@]}"`, true},
	{`c=$(get_cli); $c s3 ls`, true},
	{`"$1" s3 ls`, true},
	// a script that isnt a literal, in sh -c, eval, a here-string, a pipe or source
	{`cmd="aws s3 ls"; sh -c "$cmd"`, true},
	{`sh -c "$cmd"`, true},
	{`cmd="aws s3 ls"; eval "$cmd"`, true},
	{`eval "$cmd"`, true},
	{`cmd="aws s3 ls"; bash <<<"$cmd"`, true},
	{`cmd="aws s3 ls"; echo "$cmd" | bash`, true},
	{`source <(sed 's/^# //' plan.txt)`, true},
	{`source "$plan"`, true},
	// a trap's command, and a function that hands its arguments to a runner or a shell
	{`trap 'env aws s3 ls' EXIT`, true},
	{`trap "sudo kubectl delete ns shop" EXIT`, true},
	{`run(){ env "$@"; }; run aws s3 ls`, true},
	{`run(){ local c=$1; shift; exec "$c" "$@"; }; run aws s3 ls`, true},
	{`f(){ bash -c "$1"; }; f "aws s3 ls"`, true},
	// a runner's flags in any spelling, and runners the scan doesnt follow
	{`names | xargs -0n 1 aws s3 rm`, true},
	{`sudo -nu root aws s3 ls`, true},
	{`sudo --user root aws s3 ls`, true},
	{`sudo --user=root kubectl get ns`, true},
	{`nice --bogus kubectl get ns`, true},
	{`strace -f kubectl get ns`, true},
	{`alias k=kubectl`, true},
	{`busybox sh -c "kubectl get ns"`, true},
	{`su -c "aws s3 ls" shop`, true},
	{`su shop -c "gcloud info"`, true},
	{`watch 'kubectl get pods'`, true},
	{`watch -x kubectl get pods`, true},
	{`printf kubectl | xargs -I{} {} get ns`, true},
	{`unset -f kubectl; kubectl get ns`, true},
	// what they must still let through
	{`trap cleanup EXIT`, false},
	{`trap - EXIT`, false},
	{`trap '' INT TERM`, false},
	{`trap 'rm -rf "$work"' EXIT`, false},
	{`cmd=jq; "$cmd" .items`, false},
	{`source "$here/e2e-lib.sh"`, false},
	{`source "$here/fixture-$cloud.sh"`, false},
	{`watch -n 5 'echo shop'`, false},
	{`su -c "echo shop" shop`, false},
	{`busybox echo kubectl`, false},
	{`names | xargs -0n 1 echo kubectl`, false},
	{`e2e_timed "$cli" s3 ls`, false},
	{`quiet(){ "$@"; }; quiet kubectl get ns`, false},
	{`run(){ local c=$1; shift; "$c" "$@"; }; run kubectl get ns`, false},
	{`f(){ bash -c "$1"; }; f "timeout 30 aws s3 ls"`, false},
	// files and recipes the scan never reads
	{`parallel ::: "aws s3 ls"`, true},
	{`parallel -j 2 ::: "gcloud info"`, true},
	{`make e2e-down`, true},
	{`make`, true},
	{`bash ./x.bash`, true},
	{`./noext`, true},
	{`"$dir/noext" shop`, true},
	{`make -C "$root" -s build`, false},
	{`bash ./deploy/helm/install.sh`, false},
	{`parallel echo ::: shop`, false},
}

// TestScanFailsClosed checks the rules on failClosedRows
func TestScanFailsClosed(t *testing.T) {
	for _, c := range failClosedRows {
		if got := flagged(t, c.src); (got != "") != c.want {
			t.Errorf("rules on %q: %q, want refused %v", c.src, got, c.want)
		}
	}
}

// TestBareCallsNeedABinding checks a bare call passes only in a script a bound run sources, as the eighth review found sweep.sh's gcloud delete
// passed though groundtruth/run.sh never ran e2e_bound_clis
func TestBareCallsNeedABinding(t *testing.T) {
	for _, c := range []struct {
		bind string
		want bool
	}{{"", true}, {"e2e_bound_clis 600\n", false}} {
		dir := t.TempDir()
		run, lib := filepath.Join(dir, "run.sh"), filepath.Join(dir, "lib", "sweep.sh")
		if err := os.MkdirAll(filepath.Dir(lib), 0o700); err != nil {
			t.Fatal(err)
		}
		src := "set -euo pipefail\nhere=$(dirname \"$0\")\nsource \"$here/lib/sweep.sh\"\n" + c.bind + "gt_sweep\n"
		if err := os.WriteFile(run, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lib, []byte("gt_sweep() {\n  gcloud compute disks delete shop --quiet\n}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := newCLIScan([]string{run, lib})
		if err != nil {
			t.Fatal(err)
		}
		calls, _, err := s.file(lib)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, k := range calls {
			if why := guarded(k); why != "" {
				got = why
			}
		}
		if (got != "") != c.want {
			t.Errorf("sweep.sh's gcloud delete with the run binding %q: %q, want refused %v", c.bind, got, c.want)
		}
	}
}

// TestLockTrapExemptsOneLine checks kube.sh's exemption covers its lock trap only, a second EXIT trap in it is refused
func TestLockTrapExemptsOneLine(t *testing.T) {
	raw := regexp.MustCompile(`(?m)^\s*trap +[^-].* EXIT\b`)
	f := "groundtruth/lib/kube.sh"
	s := read(t, f)
	if m := raw.FindString(trapText(t, f, s)); m != "" {
		t.Errorf("%s has an EXIT trap past its lock trap: %q", f, m)
	}
	if raw.FindString(trapText(t, f, s+"trap cleanup EXIT\n")) == "" {
		t.Errorf("a second EXIT trap in %s passes the trap rules", f)
	}
}

// launchForms are the ways a script starts a command, the command at {}, and whether it runs in a child shell, which has no functions,
// or through eval, which the rules refuse like a runner
var launchForms = []struct {
	form        string
	child, eval bool
}{
	{"{}", false, false},
	{"x=$({})", false, false},
	{"x=`{}`", false, false},
	{"if ! {}; then :; fi", false, false},
	{"{ {}; }", false, false},
	{"( {} )", false, false},
	{"true && {}", false, false},
	{"false || {}", false, false},
	{"case a in a) {} ;; esac", false, false},
	{"for i in 1; do {}; done", false, false},
	{"while {}; do break; done", false, false},
	{"diff <({}) want", false, false},
	{"y=1; {}", false, false},
	{"cat <<EOF\n$({})\nEOF", false, false},
	{`echo "$({})"`, false, false},
	{"[[ -n $({}) ]]", false, false},
	{`source <(echo "{}")`, false, false},
	{`eval "{}"`, false, true},
	{`sh -c "{}"`, true, false},
	{`bash -c '{}'`, true, false},
	{`bash -lc "{}"`, true, false},
	{`bash -ec "{}"`, true, false},
	{`sh -xc "{}"`, true, false},
	{`bash --norc -c "{}"`, true, false},
	{`bash -euo pipefail -c "{}"`, true, false},
	{`dash -c "{}"`, true, false},
	{`zsh -c "{}"`, true, false},
	{`ksh -c '{}'`, true, false},
	{`"$SHELL" -c "{}"`, true, false},
	{`/bin/bash -c "{}"`, true, false},
	{"bash <<EOF\n{}\nEOF", true, false},
	{"bash -s <<'EOF'\n{}\nEOF", true, false},
	{`sh <<<"{}"`, true, false},
	{`echo "{}" | bash`, true, false},
	{`printf '%s\n' "{}" | bash -s`, true, false},
	{"cat <<EOF | sh\n{}\nEOF", true, false},
	{`bash <(echo "{}")`, true, false},
	{`bash < <(echo "{}")`, true, false},
	{`nohup bash -c "{}" &`, true, false},
	{`until_ok 120 sh -c "{}"`, true, false},
	{`sudo sh -c "{}"`, true, false},
	{`env bash -c "{}"`, true, false},
	{`x=$(sh -c "{}")`, true, false},
	{`bash -c "bash -c '{}'"`, true, false},
	{`flock /tmp/shop.lock -c "{}"`, true, false},
}

// wrapper is a way to put a CLI in a command, and its kind: bare keeps the function, bound gives it a deadline in a child shell,
// flag bounds it with its own flag, and run skips the function
type wrapper struct {
	name, kind string
	cmd        func(cli string) string
}

// wrappers are the ways a CLI goes in a command
var wrappers = []wrapper{
	{"bare", "bare", func(c string) string { return c + " get ns" }},
	{"backslash", "bare", func(c string) string { return `\` + c + " get ns" }},
	{"assignment", "bare", func(c string) string { return "x=1 " + c + " get ns" }},
	{"env assignment", "bare", func(c string) string { return "KUBECONFIG=k " + c + " get ns" }},
	{"redirect first", "bare", func(c string) string { return "2>/dev/null " + c + " get ns" }},
	{"own flag", "flag", func(c string) string { return c + " " + ownFlag[c] + " get ns" }},
	{"env", "run", func(c string) string { return "env " + c + " get ns" }},
	{"env var", "run", func(c string) string { return "env KUBECONFIG=k " + c + " get ns" }},
	{"exec", "run", func(c string) string { return "exec " + c + " get ns" }},
	{"exec tab", "run", func(c string) string { return "exec\t" + c + " get ns" }},
	{"command", "run", func(c string) string { return "command " + c + " get ns" }},
	{"command -p", "run", func(c string) string { return "command -p " + c + " get ns" }},
	{"builtin", "run", func(c string) string { return "builtin " + c + " get ns" }},
	{"nohup", "run", func(c string) string { return "nohup " + c + " get ns" }},
	{"time", "run", func(c string) string { return "time " + c + " get ns" }},
	{"nice", "run", func(c string) string { return "nice " + c + " get ns" }},
	{"nice -n", "run", func(c string) string { return "nice -n 5 " + c + " get ns" }},
	{"sudo", "run", func(c string) string { return "sudo -E " + c + " get ns" }},
	{"sudo env", "run", func(c string) string { return "sudo -u shop env " + c + " get ns" }},
	{"stdbuf", "run", func(c string) string { return "stdbuf -oL " + c + " get ns" }},
	{"watch", "run", func(c string) string { return "watch -n 5 " + c + " get ns" }},
	{"setsid", "run", func(c string) string { return "setsid -f " + c + " get ns" }},
	{"xargs", "run", func(c string) string { return "xargs " + c + " get ns" }},
	{"xargs -n", "run", func(c string) string { return "xargs -n 1 " + c + " get ns" }},
	{"xargs -I", "run", func(c string) string { return "xargs -I{} " + c + " get {}" }},
	{"find -exec", "run", func(c string) string { return "find . -name x -exec " + c + ` get {} \;` }},
	{"timeout", "bound", func(c string) string { return "timeout 60 " + c + " get ns" }},
	{"timeout -s", "bound", func(c string) string { return "timeout -s KILL 60 " + c + " get ns" }},
	{"gtimeout -k", "bound", func(c string) string { return "gtimeout -k 5 60 " + c + " get ns" }},
	{"path", "run", func(c string) string { return "/usr/local/bin/" + c + " get ns" }},
	{"relative path", "run", func(c string) string { return "./bin/" + c + " get ns" }},
	{"command -v", "run", func(c string) string { return "$(command -v " + c + ") get ns" }},
	{"type -P", "run", func(c string) string { return "$(type -P " + c + ") get ns" }},
}

// ownFlag is the flag that bounds a CLI's call by itself, only kubectl and aws have one
var ownFlag = map[string]string{"kubectl": "--request-timeout=60s", "aws": "--cli-read-timeout 60"}

// launchCell is one launch form with one wrapper of one CLI, and whether the rules must refuse it
type launchCell struct {
	src  string
	cli  string
	want bool
}

// launchCells crosses every launch form with every wrapper of every CLI e2e_bound_clis wraps
func launchCells() []launchCell {
	var out []launchCell
	for _, f := range launchForms {
		for _, w := range wrappers {
			for _, c := range boundCLIs {
				if w.kind == "flag" && ownFlag[c] == "" {
					continue
				}
				want := w.kind == "run" || w.kind == "bound" || f.eval
				if f.child {
					want = w.kind != "bound" && w.kind != "flag"
				}
				out = append(out, launchCell{strings.ReplaceAll(f.form, "{}", w.cmd(c)), c, want})
			}
		}
	}
	return out
}

// TestScanCrossesLaunchForms checks the scan lists the CLI's call in every cell of launchCells, and the rules refuse the cells they must
func TestScanCrossesLaunchForms(t *testing.T) {
	cells := launchCells()
	if len(cells) < 1000 {
		t.Fatalf("only %d cells", len(cells))
	}
	for _, c := range cells {
		calls, _, err := testScan(t).src("cell.sh", c.src)
		if err != nil {
			t.Errorf("%q doesnt parse: %v", c.src, err)
			continue
		}
		listed := false
		for _, k := range calls {
			listed = listed || k.Name == c.cli
		}
		if !listed {
			t.Errorf("scan of %q lists no %s call: %+v", c.src, c.cli, calls)
		}
		if got := flagged(t, c.src); (got != "") != c.want {
			t.Errorf("rules on %q: %q, want refused %v", c.src, got, c.want)
		}
	}
}

// TestScanFollowsStderr checks where the scan says a call's stderr goes, for a rule on what a CLI's words can leak
func TestScanFollowsStderr(t *testing.T) {
	for _, c := range []struct{ src, want string }{
		{"kubectl get ns", "tty"},
		{"kubectl get ns 2>/dev/null", "/dev/null"},
		{"kubectl get ns >/dev/null 2>&1", "/dev/null"},
		{"kubectl get ns 2>&1 >/dev/null", "tty"},
		{"kubectl get ns &>/dev/null", "/dev/null"},
		{"{ kubectl get ns; } 2>/dev/null", "/dev/null"},
		{"x=$(kubectl get ns 2>&1)", "capture"},
		{"kubectl get ns |& grep shop", "pipe"},
		{"kubectl get ns 2>&1 | grep shop", "pipe"},
		{`sh -c "kubectl get ns" 2>"$log"`, "file"},
		{"retry kube 300 -- kubectl get ns 2>/dev/null", "/dev/null"},
		{"quiet() { local n=$1; shift; \"$@\"; }\nquiet ns kubectl get ns", "tty"},
	} {
		calls, _, err := testScan(t).src("row.sh", c.src)
		if err != nil || len(calls) != 1 {
			t.Errorf("scan of %q: %v, %+v", c.src, err, calls)
			continue
		}
		if calls[0].Stderr != c.want {
			t.Errorf("stderr of %q: %q, want %q", c.src, calls[0].Stderr, c.want)
		}
		// a function of the script that runs its arguments is in the chain, so a rule can ask for one, like e2e_quiet
		if strings.HasPrefix(c.src, "quiet()") && !slices.Contains(calls[0].Chain, link{"wrap", "quiet"}) {
			t.Errorf("chain of %q: %v, want the wrap quiet", c.src, calls[0].Chain)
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

// isLib takes a script and reports whether it is e2e-lib.sh or one of its parts in e2e-lib/, which define the traps the scripts set
func isLib(f string) bool {
	return f == "e2e-lib.sh" || strings.HasPrefix(f, "e2e-lib/")
}

// libText returns e2e-lib.sh and the text of its parts in e2e-lib/ after it
func libText(t *testing.T) string {
	t.Helper()
	parts, err := filepath.Glob("e2e-lib/*.sh")
	if err != nil {
		t.Fatal(err)
	}
	s := read(t, "e2e-lib.sh")
	for _, p := range parts {
		s += read(t, p)
	}
	return s
}

// scripts lists the shell scripts here, at any depth
func scripts(t *testing.T) []string {
	t.Helper()
	files, err := shellScripts(".")
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
