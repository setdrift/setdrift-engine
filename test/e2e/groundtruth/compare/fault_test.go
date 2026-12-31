package compare

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeSecret stands for a value a cluster, kubectl or a file could hold, no output of the suite may carry it
const fakeSecret = "FAKEVALUE-sd-gt-7f3a"

// check every place that once gave outside text back in an error gives only the suite's words, a fake value fed in reaching no output
func TestNoOutsideTextInFaults(t *testing.T) {
	c := &Case{ID: "lb/aks-internal", Probe: "kind-served", Meaning: MeaningSame, Expect: Expect{Source: map[string]string{"served": "true"}, Evidence: []string{"e"}},
		Translate: &Translate{Targets: []string{"gke"}}}
	r := Expand(c, "abcd1234")[0]
	dryRun := func(out string) Fact {
		o, _ := json.Marshal(out)
		return Fact{Probe: "kind-served", Cloud: "azure", Raw: map[string]json.RawMessage{"discovery": json.RawMessage(`[{"apiVersion": "v1", "kind": "Secret", "served": true}]`),
			"dry_run_exit": json.RawMessage("1"), "dry_run_output": o}}
	}
	ok := dryRun("")
	ok.Raw["dry_run_exit"] = json.RawMessage("0")
	errored := Fact{Probe: "kind-served", Cloud: "azure", Error: "deadline of 60 seconds passed, kubectl said password=" + fakeSecret}
	apply := dryRun("Error from server (Invalid): Secret \"shop\" is invalid: data.password: " + fakeSecret)

	outs := map[string]string{
		"Fact.Error, source":         SourceOnly(c, errored, "").Detail,
		"Fact.Error, target":         Judge(c, r, ok, errored, "").Detail,
		"Fact.Error, judged source":  Judge(c, r, errored, ok, "").Detail,
		"dry_run_output, source":     SourceOnly(c, apply, "").Detail,
		"dry_run_output, target":     Judge(c, r, ok, apply, "").Detail,
		"a fact's cloud":             why(Normalize(Fact{Probe: "lb-exposure", Cloud: fakeSecret + " x", Raw: map[string]json.RawMessage{"service": json.RawMessage(`{}`)}})),
		"a fact's probe":             why(Normalize(Fact{Probe: fakeSecret + " x"})),
		"a fact's answer":            why(Normalize(Fact{Probe: "finalizer", Cloud: "aws", Raw: map[string]json.RawMessage{"present_after_delete": json.RawMessage(`"` + fakeSecret + `"`)}})),
		"a bad overlay":              why(Renamespace([]byte("kind: Service\nmetadata:\n  name: !!int "+fakeSecret+"\n"), "sd-gt-abcd1234-a", "sd-gt-abcd1234-b", "abcd1234")),
		"an overlay's map key":       why(Renamespace([]byte("kind: Service\n? ["+fakeSecret+"]\n: x\n"), "sd-gt-abcd1234-a", "sd-gt-abcd1234-b", "abcd1234")),
		"an overlay's name":          why(Renamespace([]byte("kind: Secret\nmetadata:\n  name: shop "+fakeSecret+"\n"), "sd-gt-abcd1234-a", "sd-gt-abcd1234-b", "abcd1234")),
		"an overlay's namespace":     why(Renamespace([]byte("kind: Service\nmetadata:\n  name: shop\n  namespace: x "+fakeSecret+"\n"), "sd-gt-abcd1234-a", "sd-gt-abcd1234-b", "abcd1234")),
		"a bad source manifest":      whyErr(CheckSourceManifest([]byte("kind: Service\nmetadata:\n  name: !!int " + fakeSecret + "\n"))),
		"a bad decisions file":       why(Pending([]byte("- feature: !!int " + fakeSecret + "\n"))),
		"a decision's options":       why(Choose([]byte("- feature: lb/x\n  options: [\""+fakeSecret+" x\"]\n"), "lb/x", "a")),
		"a record line":              whyErr(ParseRecord(&SweepInput{}, []byte("uid "+fakeSecret+" x\n"))),
		"a record address":           why(SweepSelect(SweepInput{Cloud: "azure", Run: "abcd1234", NodeRG: "MC_x", IPs: []string{fakeSecret}, Listing: []byte(`{"resources":[],"lbs":[],"nsgs":[]}`)})),
		"a results.tsv line":         why(ReadTSV(strings.NewReader(TSVHeader + "\n" + fakeSecret + "\n"))),
		"a results.tsv first line":   why(ReadTSV(strings.NewReader(fakeSecret + "\n"))),
		"an error from outside":      Why("reading the fact", os.ErrClosed),
		"a wrapped error of outside": whyErr(Within(&os.PathError{Op: "open", Path: fakeSecret, Err: os.ErrInvalid}, "reading the fact")),
	}
	for site, out := range outs {
		if out == "" {
			t.Errorf("%s gave no words, so the test proves nothing", site)
		}
		if strings.Contains(out, fakeSecret) {
			t.Errorf("%s printed the fake value: %s", site, out)
		}
	}
}

// why gives back the words Why gives for a call's error, failing the call that gave none
func why[T any](_ T, err error) string { return whyErr(err) }

// whyErr gives back the words Why gives for an error, empty for none
func whyErr(err error) string {
	if err == nil {
		return ""
	}
	return Why("the step", err)
}

// check Why keeps a Fault's words, wrapped by Within, and says only the step for any other error
func TestWhy(t *testing.T) {
	inner := Faultf("probe %s isnt registered", "lb-exposure")
	if got := Why("judging", Within(Within(inner, "source"), "case %s", "lb/x")); got != "case lb/x: source: probe lb-exposure isnt registered" {
		t.Errorf("a wrapped Fault gave %q", got)
	}
	if got := Why("reading the fact", os.ErrInvalid); got != "reading the fact failed" {
		t.Errorf("an outside error gave %q", got)
	}
	if got := Why("x", Within(os.ErrNotExist, "reading %s", "f.json")); got != "reading f.json: it isnt there" {
		t.Errorf("a missing file gave %q", got)
	}
	if Within(nil, "x") != nil {
		t.Error("Within made an error of nil")
	}
	for in, want := range map[any]string{"shop": "shop", "arn:aws:elasticloadbalancing:us-east-2:000000000000:loadbalancer/net/x/1": "arn:aws:elasticloadbalancing:us-east-2:000000000000:loadbalancer/net/x/1", "two words": "an unnamed one", 12: "an unnamed one", "": "an unnamed one"} {
		if got := NameOf(in); got != want {
			t.Errorf("NameOf(%v) = %q, want %q", in, got, want)
		}
	}
}

// check no non-test file of the suite's oracle makes an error but as a Fault, by Faultf or Within
// an error of fmt.Errorf or errors.New would hide a Fault's words behind its own, and could carry outside text Why would then drop or print
func TestErrorsAreFaults(t *testing.T) {
	for _, dir := range []string{".", "cmd/gt"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, p := range files {
			if strings.HasSuffix(p, "_test.go") {
				continue
			}
			n++
			f, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(x ast.Node) bool {
				sel, ok := x.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && (id.Name == "fmt" && sel.Sel.Name == "Errorf" || id.Name == "errors" && sel.Sel.Name == "New") {
					t.Errorf("%s makes an error with %s.%s, use Faultf or Within", p, id.Name, sel.Sel.Name)
				}
				return true
			})
		}
		if n == 0 {
			t.Fatalf("%s has no Go files, so the test proves nothing", dir)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
