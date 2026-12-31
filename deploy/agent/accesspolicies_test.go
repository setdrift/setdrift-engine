// tests the chart's tokens and exec admission policies as rendered: what they match, that they fail closed, the version floor and the values that shape them
// test/e2e/accesspolicies.sh shows each refusing on a real API server

package agent

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"
)

// renderAccess renders the chart for the release setdrift-agent in setdrift and gives back its admission policies and bindings by name, and helm's error text
func renderAccess(t *testing.T, args ...string) (map[string]admissionregistrationv1.ValidatingAdmissionPolicy, map[string]admissionregistrationv1.ValidatingAdmissionPolicyBinding, string) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm isn't installed")
	}
	base := []string{"template", "setdrift-agent", "../../charts/setdrift-agent", "--namespace", "setdrift",
		"--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots", "--set", "rbac.renderedGroupsOnly=true"}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	if err != nil {
		return nil, nil, string(out)
	}
	policies := map[string]admissionregistrationv1.ValidatingAdmissionPolicy{}
	bindings := map[string]admissionregistrationv1.ValidatingAdmissionPolicyBinding{}
	for _, doc := range bytes.Split(out, []byte("\n---")) {
		var meta struct{ Kind string }
		if err := yaml.Unmarshal(doc, &meta); err != nil {
			t.Fatal(err)
		}
		switch meta.Kind {
		case "ValidatingAdmissionPolicy":
			var p admissionregistrationv1.ValidatingAdmissionPolicy
			if err := yaml.UnmarshalStrict(doc, &p); err != nil {
				t.Fatal(err)
			}
			policies[p.Name] = p
		case "ValidatingAdmissionPolicyBinding":
			var b admissionregistrationv1.ValidatingAdmissionPolicyBinding
			if err := yaml.UnmarshalStrict(doc, &b); err != nil {
				t.Fatal(err)
			}
			bindings[b.Name] = b
		}
	}
	return policies, bindings, ""
}

// ops gives each resource a policy matches, with its operations, like pods/exec CONNECT
func ops(p admissionregistrationv1.ValidatingAdmissionPolicy) map[string][]string {
	got := map[string][]string{}
	for _, r := range p.Spec.MatchConstraints.ResourceRules {
		for _, res := range r.Resources {
			for _, op := range r.Operations {
				got[res] = append(got[res], string(op))
			}
		}
	}
	return got
}

// check each policy matches the operations its path arrives as, fails closed, is bound to deny, and is scoped to the release's namespace
func TestAccessPolicies(t *testing.T) {
	for _, topology := range []string{"single", "split"} {
		t.Run(topology, func(t *testing.T) {
			args := []string{}
			if topology == "split" {
				keys := filepath.Join(t.TempDir(), "keys.json")
				if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
					t.Fatal(err)
				}
				args = []string{"--set", "topology=split", "--set", "destination.type=ingest", "--set", "ingest.url=https://ingest.acme.example",
					"--set", "networkPolicy.apiServer.cidrs={10.0.0.1/32}", "--set-file", "gatekeeper.serviceAccountKeys=" + keys}
			}
			policies, bindings, failed := renderAccess(t, args...)
			if failed != "" {
				t.Fatal(failed)
			}
			want := map[string]map[string][]string{
				// exec, attach and port-forward arrive as CONNECT, a debug container as UPDATE of the subresource
				"setdrift-agent-exec": {"pods/exec": {"CONNECT"}, "pods/attach": {"CONNECT"}, "pods/portforward": {"CONNECT"}, "pods/ephemeralcontainers": {"UPDATE"}},
				// a TokenRequest, a legacy token Secret, and every object that holds a pod spec
				"setdrift-agent-tokens": {"serviceaccounts/token": {"CREATE"}, "secrets": {"CREATE", "UPDATE"}, "pods": {"CREATE", "UPDATE"},
					"replicationcontrollers": {"CREATE", "UPDATE"}, "deployments": {"CREATE", "UPDATE"}, "replicasets": {"CREATE", "UPDATE"},
					"statefulsets": {"CREATE", "UPDATE"}, "daemonsets": {"CREATE", "UPDATE"}, "jobs": {"CREATE", "UPDATE"}, "cronjobs": {"CREATE", "UPDATE"}},
			}
			if len(policies) != len(want) {
				t.Fatalf("policies %v, want the 2 access policies", slices.Sorted(maps.Keys(policies)))
			}
			for name, rules := range want {
				p, ok := policies[name]
				if !ok {
					t.Fatalf("%s missing", name)
				}
				if p.Spec.FailurePolicy == nil || *p.Spec.FailurePolicy != admissionregistrationv1.Fail {
					t.Errorf("%s failurePolicy %v, want Fail", name, p.Spec.FailurePolicy)
				}
				if got := ops(p); !equalOps(got, rules) {
					t.Errorf("%s matches %v, want %v", name, got, rules)
				}
				if got := p.Spec.MatchConstraints.NamespaceSelector.MatchLabels["kubernetes.io/metadata.name"]; got != "setdrift" {
					t.Errorf("%s namespace %q, want setdrift", name, got)
				}
				b, ok := bindings[name]
				if !ok || b.Spec.PolicyName != name || !slices.Equal(b.Spec.ValidationActions, []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny}) {
					t.Errorf("%s binding %+v, want Deny on %s", name, b.Spec, name)
				}
			}
			// the exec policy knows SetDrift's pods by name, the agent's or collector's and, split, the gatekeeper's
			cond := policies["setdrift-agent-exec"].Spec.MatchConditions[0].Expression
			for _, prefix := range []string{"'setdrift-agent-'", "'setdrift-agent-gatekeeper-'"} {
				if !strings.Contains(cond, prefix) {
					t.Errorf("exec policy's pods %q don't name %s", cond, prefix)
				}
			}
			// the kubelet, and only the kubelet, gets the agent's token
			if v := policies["setdrift-agent-tokens"].Spec.Validations[0].Expression; !strings.Contains(v, "startsWith('system:node:')") {
				t.Errorf("tokens policy's TokenRequest rule %q doesn't keep the kubelet's path", v)
			}
		})
	}
}

func equalOps(a, b map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w := slices.Clone(b[k])
		v = slices.Clone(v)
		slices.Sort(v)
		slices.Sort(w)
		if !slices.Equal(v, w) {
			return false
		}
	}
	return true
}

// check the version floor: from 1.30, where ValidatingAdmissionPolicy is v1, the chart makes both; on 1.29 it installs without them and NOTES.txt says so
func TestAccessPoliciesVersionFloor(t *testing.T) {
	for _, c := range []struct {
		kube string
		want int
		note string
	}{
		{"1.29.15", 0, "older than 1.30, so the chart installed without its admission policies"},
		{"1.30.0", 2, "The admission policies setdrift-agent-tokens and setdrift-agent-exec"},
		{"1.30.0-eks-1234", 2, "The admission policies setdrift-agent-tokens and setdrift-agent-exec"},
		{"1.34.1", 2, "The admission policies setdrift-agent-tokens and setdrift-agent-exec"},
	} {
		policies, _, failed := renderAccess(t, "--kube-version", c.kube)
		if failed != "" {
			t.Fatal(failed)
		}
		if len(policies) != c.want {
			t.Errorf("Kubernetes %s: %d policies, want %d", c.kube, len(policies), c.want)
		}
		if notes := renderNotes(t, "--kube-version", c.kube); !strings.Contains(notes, c.note) {
			t.Errorf("Kubernetes %s: NOTES.txt doesn't say %q:\n%s", c.kube, c.note, notes)
		}
	}
}

// renderNotes renders NOTES.txt, which helm template leaves out, by a copy of the chart with a template that includes it
func renderNotes(t *testing.T, args ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "setdrift-agent")
	if err := os.CopyFS(dir, os.DirFS("../../charts/setdrift-agent")); err != nil {
		t.Fatal(err)
	}
	notes, err := os.ReadFile(filepath.Join(dir, "templates", "NOTES.txt"))
	if err != nil {
		t.Fatal(err)
	}
	body := `{{- define "test.notes" }}` + string(notes) + `{{- end }}` + "\nnotes: {{ include \"test.notes\" . | toJson }}\n"
	if err := os.WriteFile(filepath.Join(dir, "templates", "zz-notes-test.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	base := []string{"template", "setdrift-agent", dir, "--namespace", "setdrift", "--set", "destination.type=s3", "--set", "s3.bucket=acme-snapshots",
		"--set", "rbac.renderedGroupsOnly=true", "--show-only", "templates/zz-notes-test.yaml"}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, out)
	}
	var doc struct{ Notes string }
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Notes
}

// check the values that shape the policies: off by an explicit false, on after --reuse-values from a chart without them, break-glass groups that can't be system: groups
func TestAccessPoliciesValues(t *testing.T) {
	if policies, _, failed := renderAccess(t, "--set", "accessPolicies.enabled=false"); failed != "" || len(policies) != 0 {
		t.Errorf("accessPolicies.enabled=false: %d policies, %s", len(policies), failed)
	}
	if notes := renderNotes(t, "--set", "accessPolicies.enabled=false"); !strings.Contains(notes, "accessPolicies.enabled is false") {
		t.Errorf("NOTES.txt doesn't say the policies are off:\n%s", notes)
	}
	if policies, _, failed := renderAccess(t, "--set", "accessPolicies=null"); failed != "" || len(policies) != 2 {
		t.Errorf("without accessPolicies, as after --reuse-values: %d policies, %s", len(policies), failed)
	}
	// --set with {} gives one empty name
	for _, bad := range []string{"accessPolicies.enabled=yes", "accessPolicies.breakGlassGroups={system:masters}", "accessPolicies.breakGlassGroups={system:authenticated}", "accessPolicies.breakGlassGroups={}"} {
		_, _, failed := renderAccess(t, "--set", bad)
		if !strings.Contains(failed, "accessPolicies.") {
			t.Errorf("%s rendered, want a failure naming the value: %s", bad, failed)
		}
	}
	// an empty list leaves no break-glass path, which is allowed
	values := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(values, []byte("accessPolicies:\n  breakGlassGroups: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if policies, _, failed := renderAccess(t, "-f", values); failed != "" || policies["setdrift-agent-exec"].Spec.Variables[0].Expression != "[]" {
		t.Errorf("breakGlassGroups []: %s %s", policies["setdrift-agent-exec"].Spec.Variables[0].Expression, failed)
	}
	policies, _, failed := renderAccess(t, "--set", "accessPolicies.breakGlassGroups={acme:oncall,acme:sre}")
	if failed != "" {
		t.Fatal(failed)
	}
	var groups []string
	if err := json.Unmarshal([]byte(policies["setdrift-agent-exec"].Spec.Variables[0].Expression), &groups); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(groups, []string{"acme:oncall", "acme:sre"}) {
		t.Errorf("break-glass groups %v", groups)
	}
	// the tokens policy takes the agent's image repository from the values
	policies, _, _ = renderAccess(t, "--set", "image.repository=registry.acme.example/setdrift/agent")
	if v := policies["setdrift-agent-tokens"].Spec.Variables[1].Expression; v != `["registry.acme.example/setdrift/agent"]` {
		t.Errorf("repos %s", v)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
