// compiles every CEL expression of every admission policy the chart renders, so an expression the API server would refuse to compile, like a bare word
// where a string was meant, fails make test instead of a kind run or an install

package agent

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	celgo "github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"
)

// check that each policy's variables, match conditions, validations and messages compile, for each shape of the values that changes them
func TestPolicyExpressionsCompile(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	env, err := celgo.NewEnv(
		celgo.Variable("object", celgo.DynType), celgo.Variable("oldObject", celgo.DynType),
		celgo.Variable("request", celgo.DynType), celgo.Variable("params", celgo.DynType), celgo.Variable("variables", celgo.MapType(celgo.StringType, celgo.DynType)),
		ext.Strings(ext.StringsVersion(2)), ext.Lists(), ext.Sets(), celgo.EagerlyValidateDeclarations(true), celgo.DefaultUTCTimeZone(true))
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"template", "acme", "../../charts/setdrift-agent", "--namespace", "setdrift", "--kube-version", "1.30.0", "--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.example.com"}
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, sets := range [][]string{
		nil,
		{"--set", "rbac.syncRoles=false", "--set", "rbac.renderedGroupsOnly=true"},
		{"--set", "topology=split", "--set-file", "gatekeeper.serviceAccountKeys=" + keys, "--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}"},
		{"--set-json", `rbac.extraApiResources=[{"group":"usage.acme.example.com","resource":"usages"}]`},
		{"--set-json", `accessPolicies.breakGlassGroups=["acme:oncall","it's-on-call"]`},
	} {
		out, err := exec.Command("helm", append(append([]string{}, base...), sets...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", sets, out)
		}
		for _, doc := range bytes.Split(out, []byte("\n---")) {
			var meta struct{ Kind string }
			if err := yaml.Unmarshal(doc, &meta); err != nil || meta.Kind != "ValidatingAdmissionPolicy" {
				continue
			}
			var p admissionregistrationv1.ValidatingAdmissionPolicy
			if err := yaml.Unmarshal(doc, &p); err != nil {
				t.Fatal(err)
			}
			check := func(where, expr string) {
				if expr == "" {
					return
				}
				seen++
				if _, iss := env.Compile(expr); iss != nil && iss.Err() != nil {
					t.Errorf("%v: %s %s doesn't compile: %v", sets, p.Name, where, iss.Err())
				}
			}
			for _, v := range p.Spec.Variables {
				check("variable "+v.Name, v.Expression)
			}
			for _, m := range p.Spec.MatchConditions {
				check("match condition "+m.Name, m.Expression)
			}
			for _, v := range p.Spec.Validations {
				check("validation", v.Expression)
				check("message", v.MessageExpression)
			}
		}
	}
	if seen < 100 {
		t.Fatalf("only %d expressions were compiled", seen)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
