package e2e

import (
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"mvdan.cc/sh/v3/syntax"
)

// the bounds e2e-lib.sh gives: e2e_timed's own default, and the least kubectl and helm get from e2e_bound_clis
const (
	timedDefault = 120
	kubeFloor    = 600
	// helm's --timeout when --wait names none, and how long aws cloudformation deploy waits for its stack
	helmWaitDefault = 300
	awsDeployWait   = 3600
)

// awsWaiters are how many seconds each aws waiter the scripts may call waits at most, any other waiter fails the test until it is added
var awsWaiters = map[string]int{"cluster-active": 1200, "cluster-deleted": 1200}

// forwarder is a function that hands its arguments to a program, with the deadline it gives them of its own
type forwarder struct {
	file, deadline string
	guarded        bool
}

// waitScan finds the waits of scripts and the deadline around each
type waitScan struct {
	funcs map[string][]forwarder
	// restore is the longest --timeout of a command RESTORE.md holds, which a bash -c of one of its blocks must outlast
	restore int
	// seen counts the waits checked
	seen int
	bad  []string
}

var (
	ownDeadline = regexp.MustCompile(`^\$\{E2E_CLI_DEADLINE:-([0-9]+)\}$`)
	boundValue  = regexp.MustCompile(`(?m)^[ \t]*e2e_bound_clis ([0-9]+)$`)
	// waitVar is a --timeout read from a variable, and pastVar a deadline that is that variable and more
	waitVar = regexp.MustCompile(`^"?\$\{?([A-Za-z_][A-Za-z_0-9]*)\}?s?"?$`)
	pastVar = regexp.MustCompile(`^\$\(\(([A-Za-z_][A-Za-z_0-9]*) \+ [1-9][0-9]*\)\)$`)
)

func printed(n syntax.Node) string {
	var b strings.Builder
	syntax.NewPrinter().Print(&b, n)
	return b.String()
}

func wordText(a *syntax.Word) string {
	w := &walker{dyn: map[string]syntax.WordPart{}}
	return w.text(a)
}

// assigned returns what a call's own E2E_CLI_DEADLINE= is set to, empty when it has none
func assigned(c *syntax.CallExpr) string {
	for _, a := range c.Assigns {
		if a.Name != nil && a.Name.Value == "E2E_CLI_DEADLINE" && a.Value != nil {
			if m := ownDeadline.FindStringSubmatch(printed(a.Value)); m != nil {
				return m[1]
			}
			return printed(a.Value)
		}
	}
	return ""
}

// learn keeps each function of a script, with the deadline of its own it runs a command under, if any
func (s *waitScan) learn(f string, file *syntax.File) {
	syntax.Walk(file, func(n syntax.Node) bool {
		fd, ok := n.(*syntax.FuncDecl)
		if !ok || strings.HasPrefix(fd.Name.Value, "e2e_") {
			return true
		}
		own := forwarder{file: f}
		syntax.Walk(fd.Body, func(n syntax.Node) bool {
			c, ok := n.(*syntax.CallExpr)
			if !ok {
				return true
			}
			var words []string
			for _, a := range c.Args {
				words = append(words, wordText(a))
			}
			fw := forwarder{file: f, deadline: assigned(c), guarded: slices.Contains(words, "e2e_timed") || slices.Contains(words, "e2e_deadline")}
			if fw.guarded || fw.deadline != "" {
				own = fw
			}
			return true
		})
		s.funcs[fd.Name.Value] = append(s.funcs[fd.Name.Value], own)
		return true
	})
}

// forward returns the deadline a function gives what it runs, its own file's first, a cloud CLI's name only in its own file
func (s *waitScan) forward(f, name string) (forwarder, bool) {
	for _, fw := range s.funcs[name] {
		if fw.file == f {
			return fw, true
		}
	}
	if slices.Contains(cloudCLIs, name) || len(s.funcs[name]) == 0 {
		return forwarder{}, false
	}
	return s.funcs[name][0], true
}

// seconds reads a --timeout like 5m, 180s or 180
func seconds(t string) (int, bool) {
	if n, err := strconv.Atoi(t); err == nil {
		return n, true
	}
	d, err := time.ParseDuration(t)
	return int(d / time.Second), err == nil
}

// wait is one wait of a command: its flag, and how long it takes, in seconds or as the script wrote it
type wait struct {
	flag, expr string
	secs       int
}

// waits returns how long a command waits by its own words
func (s *waitScan) waits(at string, args []*syntax.Word, words []string) []wait {
	var out []wait
	has := func(w string) bool { return slices.Contains(words, w) }
	isKind := words[0] == "kind" || has("kind") && has("create")
	timeoutGiven := false
	for i, t := range words {
		flag, val, joined := strings.Cut(t, "=")
		switch flag {
		case "--timeout", "--wait-timeout", "--request-timeout", "--cli-read-timeout":
		case "--wait":
			if !isKind {
				continue
			}
		default:
			continue
		}
		raw := ""
		if joined {
			_, raw, _ = strings.Cut(printed(args[i]), "=")
		} else if i+1 < len(words) {
			val, raw = words[i+1], printed(args[i+1])
		}
		timeoutGiven = timeoutGiven || flag == "--timeout"
		if n, ok := seconds(val); ok {
			out = append(out, wait{flag: flag, secs: n})
		} else {
			out = append(out, wait{flag: flag, expr: raw})
		}
	}
	// a helm or a function of helm's, like helm_in, waits 5 minutes unless --timeout says otherwise
	if has("--wait") && !timeoutGiven && !isKind && slices.ContainsFunc(words, func(w string) bool {
		return strings.Contains(w, "helm") || w == "uninstall" || w == "upgrade"
	}) {
		out = append(out, wait{flag: "helm --wait", secs: helmWaitDefault})
	}
	if has("rollout") && has("status") && !timeoutGiven {
		s.bad = append(s.bad, at+": rollout status with no --timeout waits for ever")
	}
	if has("cloudformation") && has("deploy") {
		out = append(out, wait{flag: "cloudformation deploy", secs: awsDeployWait})
	}
	if i := slices.Index(words, "wait"); i >= 0 && i+1 < len(words) && slices.ContainsFunc(words[:i], func(w string) bool { return w == "eks" || w == "ec2" || w == "cloudformation" }) {
		n, ok := awsWaiters[words[i+1]]
		if !ok {
			s.bad = append(s.bad, at+": add how long aws waits for "+words[i+1]+" to awsWaiters")
		}
		out = append(out, wait{flag: "aws wait", secs: n})
	}
	return out
}

// check walks a script, bound what its e2e_bound_clis gives, 0 when it never runs it
func (s *waitScan) check(f string, file *syntax.File, bound int) {
	syntax.Walk(file, func(n syntax.Node) bool {
		c, ok := n.(*syntax.CallExpr)
		if !ok || len(c.Args) == 0 {
			return true
		}
		var words []string
		for _, a := range c.Args {
			words = append(words, wordText(a))
		}
		at := f + ":" + strconv.Itoa(int(c.Pos().Line()))
		// e2e_bash gives its script the functions of e2e_bound_clis, so that script is checked as the outer one is
		if i := slices.Index(words, "-c"); i > 0 && words[0] == "e2e_bash" && i+1 < len(words) {
			if inner, err := parse(f, words[i+1]); err == nil {
				s.check(f, inner, bound)
			}
		}
		waits := s.waits(at, c.Args, words)
		guarded := slices.Contains(words, "e2e_timed") || slices.Contains(words, "e2e_deadline")
		// a bash -c of a script the scan cant read, run under a deadline, is a RESTORE.md block
		if i := slices.Index(words, "-c"); guarded && slices.Contains(words, "bash") && i >= 0 && i+1 < len(words) && strings.Contains(words[i+1], dynMark) {
			waits = append(waits, wait{flag: "a RESTORE.md block's", secs: s.restore})
		}
		if len(waits) == 0 {
			return true
		}
		deadline := assigned(c)
		if fw, ok := s.forward(f, words[0]); ok {
			guarded = guarded || fw.guarded
			if deadline == "" {
				deadline = fw.deadline
			}
		}
		cli := bound
		if cli == 0 {
			cli = timedDefault
		}
		cloud := slices.ContainsFunc([]string{"az", "aws", "gcloud", "eksctl"}, func(p string) bool {
			return slices.Contains(words, p) || strings.HasSuffix(words[0], "_"+p)
		})
		for _, w := range waits {
			s.seen++
			// a deadline past a variable's wait is past a request's short timeout too
			if w.expr == "" && w.flag == "--request-timeout" && pastVar.MatchString(deadline) {
				continue
			}
			limit := 0
			switch {
			case deadline != "":
				limit, _ = strconv.Atoi(deadline)
			case guarded || cloud:
				limit = cli
			case words[0] == "kind" || words[0] == "phase" && slices.Contains(words, "kind"):
				// kind gets no function, so nothing bounds it
				continue
			default:
				limit = max(kubeFloor, bound)
			}
			switch {
			case w.expr != "":
				v, d := waitVar.FindStringSubmatch(w.expr), pastVar.FindStringSubmatch(deadline)
				if v == nil || d == nil || v[1] != d[1] {
					s.bad = append(s.bad, at+": "+w.flag+" "+w.expr+" needs E2E_CLI_DEADLINE=$((var + margin)) of the same variable on the call")
				}
			case limit <= 0:
				s.bad = append(s.bad, at+": the deadline "+deadline+" cant be compared with "+w.flag)
			case w.secs >= limit:
				s.bad = append(s.bad, at+": "+w.flag+" of "+strconv.Itoa(w.secs)+"s isnt under its deadline of "+strconv.Itoa(limit)+"s: "+strings.Join(words, " "))
			}
		}
		return true
	})
}

// restoreWait returns the longest --timeout of the commands setdrift writes into RESTORE.md
func restoreWait(t *testing.T) int {
	t.Helper()
	files, err := filepath.Glob("../../pkg/emit/kustomize/*.go")
	if err != nil {
		t.Fatal(err)
	}
	longest := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		for _, m := range regexp.MustCompile(`--timeout=([0-9]+[smh])`).FindAllStringSubmatch(read(t, f), -1) {
			n, _ := seconds(m[1])
			longest = max(longest, n)
		}
	}
	if longest == 0 {
		t.Fatal("no --timeout found in what setdrift writes into RESTORE.md")
	}
	return longest
}

// scanWaits checks the waits of scripts, by name, against their deadlines
func scanWaits(t *testing.T, restore int, srcs map[string]string) *waitScan {
	t.Helper()
	s := &waitScan{funcs: map[string][]forwarder{}, restore: restore}
	parsed := map[string]*syntax.File{}
	var names []string
	for f, src := range srcs {
		file, err := parse(f, src)
		if err != nil {
			t.Fatal(err)
		}
		parsed[f] = file
		names = append(names, f)
	}
	slices.Sort(names)
	for _, f := range names {
		s.learn(f, parsed[f])
	}
	for _, f := range names {
		bound := 0
		if m := boundValue.FindStringSubmatch(srcs[f]); m != nil {
			bound, _ = strconv.Atoi(m[1])
		}
		s.check(f, parsed[f], bound)
	}
	return s
}

// TestEveryWaitFitsItsDeadline checks each command's own --timeout or wait is under the deadline around it, else the deadline cuts a wait that
// was still going and the run reads it as failed, like a namespace delete read as still there
func TestEveryWaitFitsItsDeadline(t *testing.T) {
	srcs := map[string]string{}
	for _, f := range scripts(t) {
		if !strings.HasSuffix(f, "-test.sh") {
			srcs[f] = read(t, f)
		}
	}
	restore := restoreWait(t)
	if restore >= kubeFloor {
		t.Errorf("RESTORE.md waits %ds, which kubectl's deadline of %ds would cut", restore, kubeFloor)
	}
	s := scanWaits(t, restore, srcs)
	for _, b := range s.bad {
		t.Error(b)
	}
	// a scan that finds few waits has stopped reading them
	if s.seen < 100 {
		t.Errorf("only %d waits found in the scripts", s.seen)
	}
	lib := libText(t)
	for _, d := range []string{"${e2e_cli_limit:-" + strconv.Itoa(timedDefault) + "}", "${E2E_KUBE_DEADLINE:-" + strconv.Itoa(kubeFloor) + "}"} {
		if !strings.Contains(lib, d) {
			t.Errorf("e2e-lib.sh and its parts no longer have %s, update the bounds here", d)
		}
	}
}

// TestWaitRulesCatchLongWaits checks the rules above on the shapes they must refuse and the ones they must let through
func TestWaitRulesCatchLongWaits(t *testing.T) {
	const bind = "e2e_bound_clis 120\n"
	for _, c := range []struct {
		src  string
		want bool
	}{
		{`kubectl wait --for=delete ns/shop --timeout=900s`, true},
		{`kubectl wait --for=delete ns/shop --timeout=600s`, true},
		{`kubectl wait --for=delete ns/shop --timeout 599s`, false},
		{`k -n shop rollout status deploy/cart --timeout 15m`, true},
		{`k -n shop rollout status deploy/cart`, true},
		{`E2E_CLI_DEADLINE=960 kubectl wait --for=delete ns/shop --timeout=900s`, false},
		{`kubectl wait --for=delete ns/shop --timeout="$("$gt" deadline)s"`, true},
		{`kubectl wait --for=delete ns/shop --timeout="${secs}s"`, true},
		{`E2E_CLI_DEADLINE=$((secs + 60)) kubectl wait --for=delete ns/shop --timeout="${secs}s"`, false},
		{`E2E_CLI_DEADLINE=$((other + 60)) kubectl wait --for=delete ns/shop --timeout="${secs}s"`, true},
		{`e2e_timed helm install cart ./cart --wait`, true},
		{`helm_in(){ e2e_deadline "$bin" "$@"; }; helm_in install cart ./cart --wait --timeout 5m`, true},
		{`helm install cart ./cart --wait`, false},
		{`aws cloudformation deploy --stack-name shop`, true},
		{`E2E_CLI_DEADLINE=3900 aws cloudformation deploy --stack-name shop`, false},
		{`e2e_bash -c 'aws cloudformation deploy --stack-name shop'`, true},
		{`e2e_timed aws eks wait cluster-active --name shop`, true},
		{`aws eks wait nodegroup-active --cluster-name shop`, true},
		{`E2E_CLI_DEADLINE=120 e2e_timed bash -c "$block"`, true},
		{`E2E_CLI_DEADLINE=600 e2e_timed bash -c "$block"`, false},
		{`kind create cluster --name shop --wait 180s`, false},
	} {
		s := scanWaits(t, 300, map[string]string{"row.sh": bind + c.src})
		if got := len(s.bad) > 0; got != c.want {
			t.Errorf("wait rules on %q: %q, want refused %v", c.src, s.bad, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
