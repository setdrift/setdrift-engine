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

// funcHead finds the first line of a function, at any indent, written name() or function name, with or without the parentheses,
// its first group the indent, the last the rest of the line after the brace
var funcHead = regexp.MustCompile(`^(\s*)(function +[A-Za-z_][A-Za-z_0-9-]*( *\(\))?|[A-Za-z_][A-Za-z_0-9-]*\(\)) *[{(](.*)$`)

// hereDoc finds a heredoc's start, its delimiter quoted or not, and whether it is <<-, which lets the end be indented with tabs
// a here-string, <<<, is no heredoc, nor is a shift in $(( )), which the first group's space or quote before the delimiter tells apart from a heredoc's
var hereDoc = regexp.MustCompile(`(^|[^<])<<(-?) *['"]?([A-Za-z_][A-Za-z_0-9]*)['"]?`)

// arith finds an arithmetic expansion or command, $(( )) or (( )), whose << is a shift
var arith = regexp.MustCompile(`\(\([^)]*\)\)`)

// funcEnd finds a function's closing brace or parenthesis at an indent, alone or with a redirect or a comment after it, the first group the indent
var funcEnd = regexp.MustCompile(`^(\s*)[})]\s*([0-9]*[<>].*|#.*)?$`)

// callBefore takes the part of a script before its e2e_bound_clis and returns its first call that runs there, outside any function body
// and any heredoc, whose lines are text, not commands
func callBefore(s string) string {
	inFunc, end, doc, dash := false, "", "", false
	for _, line := range strings.Split(s, "\n") {
		switch {
		case doc != "":
			if line == doc || dash && strings.TrimLeft(line, "\t") == doc {
				doc = ""
			}
			continue
		case inFunc:
			m := funcEnd.FindStringSubmatch(line)
			inFunc = m == nil || m[1] != end
			continue
		case strings.HasPrefix(strings.TrimSpace(line), "#"):
			continue
		}
		if m := funcHead.FindStringSubmatch(line); m != nil {
			// a body on the same line is a function of one line, else the body runs to the brace at the same indent
			if strings.TrimSpace(m[4]) == "" {
				inFunc, end = true, m[1]
			}
			continue
		}
		if topCall.MatchString(line) || runnerCall.MatchString(code(line)) || pathCall.MatchString(code(line)) {
			return strings.TrimSpace(line)
		}
		if m := hereDoc.FindStringSubmatch(arith.ReplaceAllString(line, "")); m != nil {
			doc, dash = m[3], m[2] == "-"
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
		"command skips the function, use e2e_timed":                  regexp.MustCompile(cmdStart + `command( +-p)* +["']?` + cli + `[^&\n]*$`),
		"a background function call hides the program's id":          regexp.MustCompile(`(?m)^\s*(kubectl|helm|az|aws|gcloud|eksctl)\b.*[^&]&$`),
		"a binary run by its path has no deadline, use e2e_deadline": regexp.MustCompile(`(?m)^\s*(PATH=\S+ )?"\$(bin|helm3|helm4)" `),
		"a child bash has no functions, use e2e_bash":                regexp.MustCompile(`\bbash -e "\$`),
		"a program runner has no functions, use e2e_timed":           runnerCall,
		"a program run by its path has no function, use e2e_timed":   pathCall,
		"nohup's child has no functions, use e2e_bash":               regexp.MustCompile(`\bnohup +(ba)?sh\b`),
		"a program found by its path has no deadline, use e2e_timed": regexp.MustCompile(`\$\((type -P|which) ` + clis + `\)`),
	}
	for _, f := range scripts(t) {
		if strings.HasSuffix(f, "-test.sh") {
			continue
		}
		s := code(read(t, f))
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

// cmdStart is where a command starts, with any variables set and redirects made before it:
// a line's start, after a separator (| ; & && || |&), a subshell's ( or a case arm's ), a bang, a group's {, a $( or a backtick,
// a keyword (then do else elif if while until), or find's -exec, -execdir, -ok or -okdir
const cmdStart = `(?m)(^|[|;&()!{` + "`" + `]|\$\(|\b(then|do|else|elif|if|while|until)\b|` + findExec + `) *([A-Za-z_][A-Za-z_0-9]*=\S* +|[0-9]*[<>]+&?[^\s<>]+ +)*`

// runners are the programs that run the command after them: env, exec, eval, xargs, nohup, setsid, time, watch, command, nice, ionice, stdbuf, sudo, doas,
// chrt, taskset, flock, unbuffer, caffeinate and parallel, and timeout and gtimeout, which bound what they run
const runners = `env|exec|eval|xargs|nohup|setsid|time|watch|command|nice|ionice|stdbuf|sudo|doas|chrt|taskset|flock|unbuffer|caffeinate|parallel|timeout|gtimeout`

// runnerOf gives a runner of the names given, by its name or its path, with the flags, values, variables, numbers, paths and {} it takes before the command it runs
func runnerOf(names string) string {
	return `(\S*/)?(` + names + `)( +-\S+( +[^-\s]\S*)?| +[A-Za-z_][A-Za-z_0-9]*=\S*| +[0-9]\S*| +\{\}| +[./~$]\S*)* +["']?`
}

// runner is any of the runners
var runner = runnerOf(runners)

// findExec is find's -exec, -execdir, -ok or -okdir, which runs the command after it
const findExec = `(^|\s)-(exec|execdir|ok|okdir) +["']?`

// cli is a cloud CLI, kubectl or helm as a command runs it, by its name or its path, ending at a space, a quote, a separator or the line's end, so deploy/helm/values.yaml isn't one
const cli = `(\S*/)?(kubectl|helm|az|aws|gcloud|eksctl)([\s"'` + "`" + `;|&)]|$)`

// runnerCall finds a cloud CLI, kubectl or helm run by a runner, a chain of them or find's -exec, like sudo -E env kubectl or { time kubectl get ns; }, which skips the functions of e2e_bound_clis
// command alone in front is left to its own rule, which lets a call in the background through, so $! is the program's id
var runnerCall = regexp.MustCompile(cmdStart + `(command( +-p)* +)?` + runnerOf(strings.ReplaceAll(runners, "command|", "")) + `(` + runner + `)*` + cli +
	`|` + findExec + `(` + runner + `)*` + cli)

// pathCall finds a cloud CLI, kubectl or helm run by its path, like /usr/local/bin/kubectl or "$dir/helm", which skips the functions of e2e_bound_clis
var pathCall = regexp.MustCompile(cmdStart + `["']?(\S*/)(kubectl|helm|az|aws|gcloud|eksctl)([\s"'` + "`" + `;|&)]|$)`)

// code takes a script and returns it with its comments blanked, whole-line ones and those after code, so prose never trips a rule
// a # starts a comment only at a line's start or after a space, outside quotes, as in bash, so $# and ${#a[@]} stay
func code(s string) string {
	lines := strings.Split(s, "\n")
	for n, line := range lines {
		var q byte
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case q != 0:
				if c == '\\' && q == '"' {
					i++
				} else if c == q {
					q = 0
				}
			case c == '\\':
				i++
			case c == '\'' || c == '"':
				q = c
			case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
				lines[n] = line[:i]
				i = len(line)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// TestPastRulesSkipProse checks the rules of TestNoCallGetsPastItsDeadline on comments and words, which they must let through,
// and on the calls they must still refuse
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
		{"elif time aws s3 ls; then", true},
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
		{"shop) time kubectl get ns ;;", true},
		{"diff <(sudo kubectl get ns) want", true},
		{"names | parallel kubectl delete pod", true},
		{"echo the first time kubectl ran", false},
		{"say \"run it with env when you need to\"", false},
		{"time make build", false},
		{"nohup ./deploy/helm/install.sh", false},
		{"env | grep KUBECONFIG", false},
	} {
		if got := runnerCall.MatchString(code(c.src)); got != c.want {
			t.Errorf("runner rule on %q: %v, want %v", c.src, got, c.want)
		}
	}
	for _, c := range []struct {
		src  string
		want bool
	}{
		{"/usr/local/bin/kubectl get ns", true},
		{`"$dir/helm" list`, true},
		{"x=$(./bin/aws s3 ls)", true},
		{"if ~/google-cloud-sdk/bin/gcloud info; then", true},
		{"cat deploy/helm/values.yaml", false},
		{"./deploy/helm/install.sh", false},
		{"kubectl get ns", false},
		{"e2e_timed 30 /usr/local/bin/kubectl get ns", false},
	} {
		if got := pathCall.MatchString(code(c.src)); got != c.want {
			t.Errorf("path rule on %q: %v, want %v", c.src, got, c.want)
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

// shCall finds a cloud CLI, kubectl or helm where a command starts, after any chain of runners, by its name or its path,
// so a path like deploy/helm/values.yaml or a word like aws in an echo isn't one
// its group run is the runners in front, rest the call to the end of its command
var shCall = regexp.MustCompile(cmdStart + `(?P<run>(` + runner + `)*)` + cli + `(?P<rest>[^|;&\n)]*)`)

// bounding finds a runner that bounds what it runs, timeout or gtimeout, and a flag that bounds a call, kubectl's --request-timeout or aws's --cli-read-timeout
var (
	bounding    = regexp.MustCompile(`(^|[\s/])g?timeout\b`)
	boundedFlag = regexp.MustCompile(`--request-timeout|--cli-read-timeout`)
)

// unbounded takes what a sh -c runs and succeeds when it calls a cloud CLI, kubectl or helm with no timeout of its own
// a kubectl call is bounded by --request-timeout, an aws call by --cli-read-timeout, and anything by a timeout or gtimeout anywhere in the runners in front of it
func unbounded(body string) bool {
	body = strings.TrimLeft(body, `'"`)
	run, rest := shCall.SubexpIndex("run"), shCall.SubexpIndex("rest")
	for _, m := range shCall.FindAllStringSubmatch(code(body), -1) {
		if bounding.MatchString(m[run]) || boundedFlag.MatchString(m[rest]) {
			continue
		}
		return true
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
		{"sh -c \"x=`gcloud info`\"", true},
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
