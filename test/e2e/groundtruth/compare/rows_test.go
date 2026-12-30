// checks that every mapping the normalizers name is a row of Rows, so the gate checks the mappings in use

package compare

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
	"testing"
)

// check that every must call in normalize.go names a row, a missing one would panic on a live fact
func TestMustCallsNameRows(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "normalize.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	ast.Inspect(f, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "must" || len(call.Args) != 4 {
			return true
		}
		var args []string
		for _, a := range call.Args {
			lit, ok := a.(*ast.BasicLit)
			if !ok {
				t.Errorf("a must call takes literals only, so this test can check it")
				return true
			}
			v, _ := strconv.Unquote(lit.Value)
			args = append(args, v)
		}
		n++
		if _, err := mean(args[0], args[1], args[2], args[3]); err != nil {
			t.Error(err)
		}
		return true
	})
	if n == 0 {
		t.Error("no must calls found")
	}
}

// check that a value no row maps is an error, never a guess
func TestMeanRefusesUnmapped(t *testing.T) {
	if _, err := mean("lb-exposure", "gcp", "exposure", "EXTERNAL_MANAGED"); err == nil {
		t.Error("EXTERNAL_MANAGED mapped without a row")
	}
	if m, err := mean("lb-exposure", "aws", "exposure", "internet-facing"); err != nil || m != "external" {
		t.Errorf("internet-facing gave %q, %v", m, err)
	}
}

// check that an image's registry port isnt read as its tag
func TestSplitImage(t *testing.T) {
	for in, want := range map[string][2]string{
		"public.ecr.aws/eks/aws-load-balancer-controller:v3.8.0":                        {"public.ecr.aws/eks/aws-load-balancer-controller", "v3.8.0"},
		"registry.example:5000/eks/aws-load-balancer-controller:v3.8.0":                 {"registry.example:5000/eks/aws-load-balancer-controller", "v3.8.0"},
		"registry.example:5000/eks/aws-load-balancer-controller":                        {"registry.example:5000/eks/aws-load-balancer-controller", "none"},
		"registry.example:5000/aws-load-balancer-controller:v3.8.0@sha256:0123456789ab": {"registry.example:5000/aws-load-balancer-controller", "v3.8.0"},
	} {
		if r, tag := splitImage(in); r != want[0] || tag != want[1] {
			t.Errorf("%s gave %s %s", in, r, tag)
		}
	}
}

// check that an external Ingress with a private address is an error, never a fact
func TestNormalizeIngressAddressAgrees(t *testing.T) {
	f := readTestFact(t, "gcp-ingress-internal.json")
	f.Raw["forwarding_rules"] = json.RawMessage(strings.ReplaceAll(string(f.Raw["forwarding_rules"]), "INTERNAL_MANAGED", "EXTERNAL"))
	if got, err := Normalize(f); err == nil || !strings.Contains(err.Error(), "external but its address is private") {
		t.Errorf("an external Ingress with a private address gave %v, %v", got, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
