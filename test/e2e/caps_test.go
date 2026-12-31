package e2e

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	"mvdan.cc/sh/v3/syntax"
	"sigs.k8s.io/yaml"
)

// capsExempt are the scripts whose agent installs may leave a request under its limit, each with its reason
var capsExempt = map[string]string{
	// sizing.sh measures the agent under the limits it is given, none among them, to size the chart; its one node is capped instead
	"sizing.sh": "it measures the agent under varied limits",
	// footprint-kind.sh records the chart's own requests beside what the agent uses, to check the chart's sizing; kind.sh's capped nodes bound it
	"footprint-kind.sh": "it measures the chart's own requests and limits",
}

// kindCreate and dockerRun find the calls that make test containers, as words anywhere in a call
var (
	kindCreate = regexp.MustCompile(`(^|[\s"'(;|&])kind\s+create\s+cluster\b`)
	dockerRun  = regexp.MustCompile(`(^|[\s"'(;|&])docker\s+(run|create)\b`)
)

// uncappedRun returns the first docker run or create in a command with no --cpus or no --memory, each read up to the next,
// so one capped run can't cover another; empty when every one is capped
func uncappedRun(text string) string {
	at := dockerRun.FindAllStringIndex(text, -1)
	for i, m := range at {
		end := len(text)
		if i+1 < len(at) {
			end = at[i+1][0]
		}
		if seg := text[m[0]:end]; !strings.Contains(seg, "--cpus") || !strings.Contains(seg, "--memory") {
			return strings.TrimSpace(seg)
		}
	}
	return ""
}

// capScan holds what scanCaps found: the calls that break a rule, and how many calls of each kind it checked
type capScan struct {
	bad              []string
	wrapped, install int
}

// scanCaps checks scripts for the two rules of a capped test: a kind cluster is made only by e2e_kind_create in e2e-lib.sh,
// and every install of charts/setdrift-agent adds -f "$e2e_capped_values", so the agent's requests equal its limits
func scanCaps(t *testing.T, srcs map[string]string) *capScan {
	t.Helper()
	s := &capScan{}
	names := make([]string, 0, len(srcs))
	for f := range srcs {
		names = append(names, f)
	}
	slices.Sort(names)
	for _, f := range names {
		file, err := parse(f, srcs[f])
		if err != nil {
			t.Fatal(err)
		}
		charts := chartVars(file)
		var fn []string
		syntax.Walk(file, func(n syntax.Node) bool {
			if n == nil {
				fn = fn[:len(fn)-1]
				return true
			}
			switch n := n.(type) {
			case *syntax.FuncDecl:
				fn = append(fn, n.Name.Value)
			case *syntax.CallExpr:
				s.call(f, fn, charts, n)
			}
			if _, ok := n.(*syntax.FuncDecl); !ok {
				fn = append(fn, "")
			}
			return true
		})
	}
	return s
}

// inside returns the innermost function a node is in, empty at the top of a script
func inside(fn []string) string {
	for i := len(fn) - 1; i >= 0; i-- {
		if fn[i] != "" {
			return fn[i]
		}
	}
	return ""
}

// chartVars returns the variables a script sets to a path of charts/setdrift-agent, like chart=$root/charts/setdrift-agent
func chartVars(file *syntax.File) []string {
	var vars []string
	syntax.Walk(file, func(n syntax.Node) bool {
		if a, ok := n.(*syntax.Assign); ok && a.Name != nil && a.Value != nil && strings.Contains(printed(a.Value), "charts/setdrift-agent") {
			vars = append(vars, a.Name.Value)
		}
		return true
	})
	return vars
}

// namesChart succeeds when a word names charts/setdrift-agent, as a path or by a variable chartVars found
func namesChart(w string, charts []string) bool {
	if strings.Contains(w, "charts/setdrift-agent") {
		return true
	}
	for _, v := range charts {
		if regexp.MustCompile(`\$(\{` + v + `\}|` + v + `\b)`).MatchString(w) {
			return true
		}
	}
	return false
}

// helmNoPods are the helm commands that name a chart but make no pods
var helmNoPods = []string{"template", "lint", "show", "package", "pull", "uninstall", "dependency", "push", "verify"}

// call checks one call against both rules
func (s *capScan) call(f string, fn []string, charts []string, c *syntax.CallExpr) {
	words := make([]string, len(c.Args))
	for i, a := range c.Args {
		words[i] = printed(a)
	}
	text := printed(c)
	// kind create cluster anywhere in the call: as the command, behind a wrapper like phase, retry or e2e_timed, or in a bash -c string
	if kindCreate.MatchString(text) {
		if filepath.Base(f) == "e2e-lib.sh" && inside(fn) == "e2e_kind_create" && len(words) >= 3 && words[0] == "kind" {
			s.wrapped++
			return
		}
		s.bad = append(s.bad, f+": kind create cluster outside e2e_kind_create leaves its nodes uncapped: "+text)
		return
	}
	// a container a test starts itself needs its own caps, behind any wrapper too
	if seg := uncappedRun(text); seg != "" {
		s.bad = append(s.bad, f+": docker run or create without --cpus and --memory: "+seg)
	}
	// any helm command on the chart but those that make no pods, so helm upgrade alone and helm "$1" count as installs,
	// as the command or behind a wrapper like allowed or check
	h := slices.Index(words, "helm")
	if h < 0 {
		return
	}
	words = words[h:]
	if !slices.ContainsFunc(words, func(w string) bool { return namesChart(w, charts) }) {
		return
	}
	if slices.ContainsFunc(words, func(w string) bool { return slices.Contains(helmNoPods, w) }) {
		return
	}
	s.install++
	if _, ok := capsExempt[filepath.Base(f)]; ok {
		return
	}
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "-f" && words[i+1] == `"$e2e_capped_values"` {
			return
		}
	}
	s.bad = append(s.bad, f+`: an install of charts/setdrift-agent without -f "$e2e_capped_values" leaves requests under limits: `+printed(c))
}

// testScripts reads every script under test/
func testScripts(t *testing.T) map[string]string {
	t.Helper()
	srcs := map[string]string{}
	err := filepath.WalkDir("..", func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".sh" {
			return err
		}
		srcs[path] = read(t, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return srcs
}

// capsStrict makes TestTestClustersAreCapped fail on what it finds; until v0.7.1 tags it only logs, so gate pull requests open now
// aren't turned red, then it turns true in a commit of its own. E2E_CAPS_STRICT=1 runs it strict now, as it does e2e-lib.sh's checks
var capsStrict = os.Getenv("E2E_CAPS_STRICT") == "1"

// TestTestClustersAreCapped checks every kind cluster a test makes goes through e2e_kind_create, and every agent install adds the capped values
func TestTestClustersAreCapped(t *testing.T) {
	s := scanCaps(t, testScripts(t))
	for _, b := range s.bad {
		if capsStrict {
			t.Error(b)
		} else {
			t.Log("WARNING, not yet a failure: " + b)
		}
	}
	if s.wrapped != 1 {
		t.Errorf("e2e_kind_create in e2e-lib.sh has %d kind create cluster calls, want 1", s.wrapped)
	}
	if s.install < 3 {
		t.Errorf("found %d installs of charts/setdrift-agent, want at least 3 (split.sh, split-steps.sh, agent.sh), the scan lost them", s.install)
	}
}

// TestCapRulesCatchUncapped checks the rules above refuse the shapes they must and let the capped ones through
func TestCapRulesCatchUncapped(t *testing.T) {
	lib := "e2e_kind_create() {\n  kind create cluster \"$@\" &\n}\n"
	for _, c := range []struct {
		src  string
		want bool
	}{
		{`kind create cluster --name shop --wait 180s`, true},
		{`phase create kind create cluster --name shop`, true},
		{`E2E_CLI_DEADLINE=600 e2e_timed kind create cluster --name shop`, true},
		{`retry kube 300 -- kind create cluster --name shop`, true},
		{`e2e_bash -c 'kind create cluster --name shop'`, true},
		{`phase create e2e_kind_create --name shop`, false},
		{`docker run --rm busybox:1.36 true`, true},
		{`e2e_timed docker run --rm busybox:1.36 true`, true},
		{`docker run --rm --cpus 0.5 --memory 256m --memory-swap 256m busybox:1.36 true`, false},
		{`docker pull busybox:1.36`, false},
		{`shop() { kind create cluster --name shop; }`, true},
		{`e2e_kind_create --name shop --wait 180s`, false},
		{`helm upgrade --install acme "$root/charts/setdrift-agent" -n setdrift --set clusterName=acme`, true},
		{`helm upgrade --install acme "$root/charts/setdrift-agent" -n setdrift -f "$e2e_capped_values" --set clusterName=acme`, false},
		{`helm --kube-context "$context" install setdrift-agent "$e2e_root/charts/setdrift-agent" -f "$values"`, true},
		{`helm template acme "$root/charts/setdrift-agent"`, false},
		{"chart=$root/charts/setdrift-agent\nhelm install setdrift-agent \"$chart\" -n setdrift", true},
		{"chart=$root/charts/setdrift-agent\nhelm \"$1\" setdrift-agent \"${chart}\" -n setdrift", true},
		{"chart=$root/charts/setdrift-agent\nhelm install setdrift-agent \"$chart\" -f \"$e2e_capped_values\"", false},
		{"chart=$root/charts/setdrift-agent\nhelm uninstall setdrift-agent -n setdrift", false},
		{"chart_dir=$root/charts\nhelm install shop \"$chart_dir/shop\"", false},
		{`helm upgrade acme "$work/charts/setdrift-agent" -n setdrift`, true},
		{`allowed "install" helm install setdrift-agent "$root/charts/setdrift-agent" -n setdrift`, true},
		{`check "install" helm install setdrift-agent "$root/charts/setdrift-agent" -f "$e2e_capped_values"`, false},
	} {
		s := scanCaps(t, map[string]string{"e2e-lib.sh": lib, "row.sh": c.src})
		if got := len(s.bad) > 0; got != c.want {
			t.Errorf("cap rules on %q: %q, want refused %v", c.src, s.bad, c.want)
		}
	}
	// a kind create at the top of a script, and the wrapper's own call outside e2e-lib.sh, are refused
	if s := scanCaps(t, map[string]string{"row.sh": "kind create cluster --name shop\n"}); len(s.bad) != 1 {
		t.Errorf("a bare kind create at the top of a script wasn't refused: %q", s.bad)
	}
	if s := scanCaps(t, map[string]string{"row.sh": lib}); len(s.bad) != 1 {
		t.Errorf("an e2e_kind_create outside e2e-lib.sh wasn't refused: %q", s.bad)
	}
}

// TestRevertedCallSitesFail reverts each real call site of e2e_kind_create to a bare kind create, as it was before the wrapper, and checks the scan refuses it
func TestRevertedCallSitesFail(t *testing.T) {
	srcs := testScripts(t)
	reverted := 0
	for f, src := range srcs {
		if filepath.Base(f) == "e2e-lib.sh" || !strings.Contains(src, "e2e_kind_create --name") {
			continue
		}
		mut := map[string]string{}
		for g, o := range srcs {
			mut[g] = o
		}
		mut[f] = strings.Replace(src, "e2e_kind_create --name", "kind create cluster --name", 1)
		if s := scanCaps(t, mut); len(s.bad) == 0 {
			t.Errorf("%s: reverted to kind create cluster, and the scan still passes", f)
		}
		reverted++
	}
	if reverted < 13 {
		t.Errorf("reverted %d call sites, want the 14 scripts' 13 or more", reverted)
	}
}

// TestWorkflowContainersCapped checks every docker run or create in the workflows' steps has --cpus and --memory
func TestWorkflowContainersCapped(t *testing.T) {
	files, err := filepath.Glob("../../.github/workflows/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		for _, b := range workflowRuns(t, f) {
			if capsStrict {
				t.Error(b)
			} else {
				t.Log("WARNING, not yet a failure: " + b)
			}
		}
	}
	if s := workflowRunsOf("e2e-local.yaml", read(t, "../../.github/workflows/e2e-local.yaml")); len(s.calls) < 2 {
		t.Errorf("found %d docker runs in e2e-local.yaml, want its 2, the scan lost them", len(s.calls))
	}
}

// runScan holds the docker runs a workflow's steps make and the ones with no caps
type runScan struct{ calls, bad []string }

// workflowRunsOf reads a workflow's steps and checks each docker run or create, a command running on to its lines ending in a backslash
func workflowRunsOf(name, src string) runScan {
	var w struct {
		Jobs map[string]struct {
			Steps []struct {
				Run string `json:"run"`
			} `json:"steps"`
		} `json:"jobs"`
	}
	var s runScan
	if err := yaml.Unmarshal([]byte(src), &w); err != nil {
		s.bad = append(s.bad, name+": "+err.Error())
		return s
	}
	for job, j := range w.Jobs {
		for _, st := range j.Steps {
			cmd := strings.ReplaceAll(st.Run, "\\\n", " ")
			for _, line := range strings.Split(cmd, "\n") {
				for range dockerRun.FindAllStringIndex(line, -1) {
					s.calls = append(s.calls, line)
				}
				if seg := uncappedRun(line); seg != "" {
					s.bad = append(s.bad, name+" "+job+": docker run without --cpus and --memory: "+seg)
				}
			}
		}
	}
	return s
}

// workflowRuns returns what is wrong with a workflow file's docker runs
func workflowRuns(t *testing.T, f string) []string {
	t.Helper()
	return workflowRunsOf(filepath.Base(f), read(t, f)).bad
}

// TestWorkflowRunRules checks the workflow rule refuses an uncapped docker run, on one line and across backslashed lines
func TestWorkflowRunRules(t *testing.T) {
	for _, c := range []struct {
		run  string
		want bool
	}{
		{"docker run --rm bash:3.2 true", true},
		{"docker run --rm \\\n  bash:3.2 true", true},
		{"docker run --rm --cpus 0.5 --memory 256m \\\n  bash:3.2 true", false},
		{"docker run --rm \\\n  --cpus 0.5 --memory 256m bash:3.2 true", false},
		{"docker pull bash:3.2", false},
		{"docker run --cpus 1 --memory 1g a; docker run b", true},
	} {
		src := "jobs:\n  shop:\n    steps:\n      - run: " + strconv.Quote(c.run) + "\n"
		if got := len(workflowRunsOf("row.yaml", src).bad) > 0; got != c.want {
			t.Errorf("workflow rule on %q: refused %v, want %v", c.run, got, c.want)
		}
	}
}

// TestCappedValuesMatchChart checks capped-values.yaml sets each SetDrift container's request equal to its limit, and the limit to the chart's own
func TestCappedValuesMatchChart(t *testing.T) {
	var capped, chart map[string]any
	if err := yaml.Unmarshal([]byte(read(t, "capped-values.yaml")), &capped); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(read(t, "../../charts/setdrift-agent/values.yaml")), &chart); err != nil {
		t.Fatal(err)
	}
	for _, path := range [][]string{{"resources"}, {"gatekeeper", "resources"}} {
		at := strings.Join(path, ".")
		for _, r := range []string{"cpu", "memory"} {
			req := quantity(t, capped, append(slices.Clone(path), "requests", r))
			limit := quantity(t, capped, append(slices.Clone(path), "limits", r))
			own := quantity(t, chart, append(slices.Clone(path), "limits", r))
			if req.Cmp(limit) != 0 {
				t.Errorf("capped-values.yaml %s: %s request %s isn't its limit %s", at, r, req.String(), limit.String())
			}
			if limit.Cmp(own) != 0 {
				msg := "capped-values.yaml " + at + ": " + r + " limit " + limit.String() + " isn't the chart's " + own.String() + ", update it"
				if capsStrict {
					t.Error(msg)
				} else {
					t.Log("WARNING, not yet a failure: " + msg)
				}
			}
		}
	}
}

// quantity reads a resource quantity at a path of a values tree, failing the test when it's missing
func quantity(t *testing.T, v map[string]any, path []string) resource.Quantity {
	t.Helper()
	var cur any = v
	for _, p := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("%s is missing", strings.Join(path, "."))
		}
		cur = m[p]
	}
	s, ok := cur.(string)
	if !ok {
		t.Fatalf("%s is %v, want a quantity", strings.Join(path, "."), cur)
	}
	q, err := resource.ParseQuantity(s)
	if err != nil {
		t.Fatalf("%s: %v", strings.Join(path, "."), err)
	}
	return q
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
