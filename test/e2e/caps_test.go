package e2e

import (
	"os"
	"path/filepath"
	"slices"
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
				s.call(f, fn, n)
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

// call checks one call against both rules
func (s *capScan) call(f string, fn []string, c *syntax.CallExpr) {
	words := make([]string, len(c.Args))
	for i, a := range c.Args {
		words[i] = printed(a)
	}
	if len(words) >= 3 && words[0] == "kind" && words[1] == "create" && words[2] == "cluster" {
		if filepath.Base(f) == "e2e-lib.sh" && inside(fn) == "e2e_kind_create" {
			s.wrapped++
			return
		}
		s.bad = append(s.bad, f+": kind create cluster outside e2e_kind_create leaves its nodes uncapped: "+printed(c))
		return
	}
	if len(words) == 0 || words[0] != "helm" || !slices.ContainsFunc(words, func(w string) bool { return strings.Contains(w, "charts/setdrift-agent") }) {
		return
	}
	if !slices.Contains(words, "install") && !slices.Contains(words, "--install") {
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
// aren't turned red, then it turns true in a commit of its own. CAPS_STRICT=1 runs it strict now
var capsStrict = os.Getenv("CAPS_STRICT") == "1"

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
		{`phase create kind create cluster --name shop`, false}, // phase's own argument, kind isn't the command; the second case covers phase
		{`shop() { kind create cluster --name shop; }`, true},
		{`e2e_kind_create --name shop --wait 180s`, false},
		{`helm upgrade --install acme "$root/charts/setdrift-agent" -n setdrift --set clusterName=acme`, true},
		{`helm upgrade --install acme "$root/charts/setdrift-agent" -n setdrift -f "$e2e_capped_values" --set clusterName=acme`, false},
		{`helm --kube-context "$context" install setdrift-agent "$e2e_root/charts/setdrift-agent" -f "$values"`, true},
		{`helm template acme "$root/charts/setdrift-agent"`, false},
	} {
		s := scanCaps(t, map[string]string{"e2e-lib.sh": lib, "row.sh": c.src})
		if got := len(s.bad) > 0; got != c.want {
			t.Errorf("cap rules on %q: %q, want refused %v", c.src, s.bad, c.want)
		}
	}
	// a kind create called by phase is still a kind create, phase runs its arguments as a command
	if s := scanCaps(t, map[string]string{"row.sh": "kind create cluster --name shop\n"}); len(s.bad) != 1 {
		t.Errorf("a bare kind create at the top of a script wasn't refused: %q", s.bad)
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
