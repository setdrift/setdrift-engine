// tests moving a workload's redacted values into a Secret it reads them from

package kustomize

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// workload builds a redacted Deployment named name with two containers that both had DB_PASSWORD, and the redactions given
func workload(name string, paths ...string) *snapshotv1alpha1.Resource {
	r := &snapshotv1alpha1.Resource{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: name,
		ManifestJson: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"` + name + `","namespace":"shop","annotations":{"note":"SETDRIFT_REDACTED"}},` +
			`"spec":{"replicas":1000000,"template":{"spec":{"containers":[` +
			`{"name":"api","image":"app:1","args":["--password","SETDRIFT_REDACTED"],"env":[{"name":"DB_PASSWORD","value":"SETDRIFT_REDACTED"}]},` +
			`{"name":"sidecar","image":"side:1","env":[{"name":"DB_PASSWORD","value":"SETDRIFT_REDACTED"}]}]}}}}`}
	// adding each redaction as a secret value
	for _, p := range paths {
		r.Redactions = append(r.Redactions, &snapshotv1alpha1.Redaction{Path: p, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE})
	}
	return r
}

// check that a workload whose values all move is applied and reads them from a new Secret, keys a name two containers share get the container in front
// one with a value that cant move, or whose Secret name is taken, stays as it was
func TestMoveSecrets(t *testing.T) {
	env := "spec.template.spec.containers[api].env[DB_PASSWORD].value"
	side := "spec.template.spec.containers[sidecar].env[DB_PASSWORD].value"
	arg := "spec.template.spec.containers[api].args[1]"
	taken := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "Secret", Namespace: "shop", Name: "taken-deployment-secrets"}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{
		workload("api", env, side, arg),
		workload("mixed", env, "metadata.annotations.note"),
		workload("taken", env),
		taken,
	}}
	// invoking moveSecrets, its defined in movesecrets.go
	out, moved := moveSecrets(s)
	// checking the snapshot given in is unchanged and the one given back has the new Secret after its workload
	if len(s.Resources) != 4 || len(out.Resources) != 5 || out.Resources[1].Name != "api-deployment-secrets" {
		t.Fatalf("resources: %d in, %d out", len(s.Resources), len(out.Resources))
	}
	w, secret := out.Resources[0], out.Resources[1]
	// checking the workload is applied now and the Secret is reference-only, both invoking ReferenceOnly, its defined in kustomize.go
	if ReferenceOnly(w) || !ReferenceOnly(secret) || !ReferenceOnly(s.Resources[0]) || !MadeByExport(secret) {
		t.Errorf("reference-only: workload %v, Secret %v", ReferenceOnly(w), ReferenceOnly(secret))
	}
	// checking the workload reads each value from the Secret, the arg through $(VAR), and the replica count is written as it was
	for _, want := range []string{
		`"valueFrom":{"secretKeyRef":{"key":"api.DB_PASSWORD","name":"api-deployment-secrets"}}`,
		`"valueFrom":{"secretKeyRef":{"key":"sidecar.DB_PASSWORD","name":"api-deployment-secrets"}}`,
		`"$(SETDRIFT_ARGS_1)"`, `{"name":"SETDRIFT_ARGS_1","valueFrom":{"secretKeyRef":{"key":"api.args.1","name":"api-deployment-secrets"}}}`,
		`"replicas":1000000`,
	} {
		// checking if the workload has it
		if !strings.Contains(w.ManifestJson, want) {
			t.Errorf("workload lacks %s:\n%s", want, w.ManifestJson)
		}
	}
	var m map[string]any
	// checking the Secret parses and has a placeholder for each key
	if err := json.Unmarshal([]byte(secret.ManifestJson), &m); err != nil {
		t.Fatal(err)
	}
	data, _ := m["data"].(map[string]any)
	// checking there are the three keys
	if len(data) != 3 || data["api.args.1"] != "U0VURFJJRlRfUkVEQUNURUQ=" {
		t.Errorf("Secret data = %v", data)
	}
	// checking RESTORE.md can copy each key from the workload
	if ms := moved[secret]; ms == nil || ms.keys[2].source != `.spec.template.spec.containers[] | select(.name == "api") | .args[1]` {
		t.Errorf("moved = %+v", ms)
	}
	// checking the other two are left as they were
	if out.Resources[2] != s.Resources[1] || out.Resources[3] != s.Resources[2] {
		t.Error("a workload that cant move was changed")
	}
	// checking a snapshot with nothing to move is given back as is
	plain := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{taken}}
	if got, _ := moveSecrets(plain); got != plain {
		t.Error("a snapshot with nothing to move was copied")
	}
}

// check that a value using $(VAR) or $$ isnt moved, an env value and an args item the redactor marked, and a value whose kept text holds $$
// Kubernetes expands those only in a literal value, so read from a Secret the value would be restored unexpanded
func TestMoveSecretsExpands(t *testing.T) {
	env := "spec.template.spec.containers[api].env[DB_PASSWORD].value"
	arg := "spec.template.spec.containers[api].args[1]"
	envMarked, argMarked := workload("env", env), workload("args", arg)
	envMarked.Redactions[0].Expands = true
	argMarked.Redactions[0].Expands = true
	// a value an older snapshot didnt mark, its kept text still shows $$
	dollar := workload("dollar", env)
	dollar.ManifestJson = strings.Replace(dollar.ManifestJson, `"env":[{"name":"DB_PASSWORD","value":"SETDRIFT_REDACTED"}]},{"name":"sidecar"`,
		`"env":[{"name":"DB_PASSWORD","value":"SETDRIFT_REDACTED$$x"}]},{"name":"sidecar"`, 1)
	// checking the value was changed for the test
	if !strings.Contains(dollar.ManifestJson, "$$x") {
		t.Fatal("test manifest unchanged")
	}
	for _, r := range []*snapshotv1alpha1.Resource{envMarked, argMarked, dollar} {
		s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{r}}
		// invoking moveSecrets, its defined in movesecrets.go, checking the snapshot is given back as is and the workload stays reference-only
		if out, moved := moveSecrets(s); out != s || len(moved) != 0 || !ReferenceOnly(r) {
			t.Errorf("%s: moved %d", r.Name, len(moved))
		}
	}
}

// check that each moved value gets its own valid Secret key, the same name in an init container and a container, twice in one container, or with characters a key cant have
// and that the copy command picks the right one of two env vars with one name
func TestMoveSecretsKeys(t *testing.T) {
	r := &snapshotv1alpha1.Resource{ApiVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "shop",
		ManifestJson: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"shop","namespace":"shop"},"spec":{"template":{"spec":{` +
			`"initContainers":[{"name":"migrate","image":"app:1","env":[{"name":"DB_PASSWORD","value":"SETDRIFT_REDACTED"}]}],` +
			`"containers":[{"name":"api","image":"app:1","env":[{"name":"DB_PASSWORD","value":"SETDRIFT_REDACTED"},` +
			`{"name":"TOKEN","value":"SETDRIFT_REDACTED"},{"name":"TOKEN","value":"SETDRIFT_REDACTED"},{"name":"db:pass word","value":"SETDRIFT_REDACTED"}]}]}}}}`}
	// adding each redaction as a secret value, TOKEN twice as the container has it twice
	for _, p := range []string{
		"spec.template.spec.initContainers[migrate].env[DB_PASSWORD].value",
		"spec.template.spec.containers[api].env[DB_PASSWORD].value",
		"spec.template.spec.containers[api].env[TOKEN].value",
		"spec.template.spec.containers[api].env[TOKEN].value",
		"spec.template.spec.containers[api].env[db:pass word].value",
	} {
		r.Redactions = append(r.Redactions, &snapshotv1alpha1.Redaction{Path: p, Reason: snapshotv1alpha1.RedactionReason_REDACTION_REASON_SECRET_VALUE})
	}
	// invoking moveSecrets, its defined in movesecrets.go
	out, moved := moveSecrets(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{r}})
	// checking the workload moved
	if len(out.Resources) != 2 {
		t.Fatalf("resources out = %d, want the workload and its Secret", len(out.Resources))
	}
	w, secret := out.Resources[0], out.Resources[1]
	ms := moved[secret]
	var keys []string
	// collecting the keys in order
	for _, k := range ms.keys {
		keys = append(keys, k.key)
	}
	want := []string{"migrate.DB_PASSWORD", "api.DB_PASSWORD", "api.TOKEN-", "api.TOKEN-", "db_pass_word"}
	// checking each key is valid, unique and as expected
	seen := map[string]bool{}
	// going through the keys, a hashed one is checked by its start
	for i, k := range keys {
		// checking if its the key expected
		if !strings.HasPrefix(k, want[i]) || (!strings.HasSuffix(want[i], "-") && k != want[i]) {
			t.Errorf("key %d = %q, want %q", i, k, want[i])
		}
		// checking if its a valid key not used before
		if !validKeyShape.MatchString(k) || seen[k] {
			t.Errorf("key %q is invalid or used twice", k)
		}
		seen[k] = true
	}
	// checking the keys are the same on another run
	if again, _ := moveSecrets(&snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{r}}); again.Resources[1].ManifestJson != secret.ManifestJson {
		t.Error("keys differ between runs")
	}
	var m struct {
		Spec struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Env []struct {
							Name      string
							Value     *string
							ValueFrom struct{ SecretKeyRef struct{ Key string } }
						}
					}
				}
			}
		}
	}
	// checking each env var reads its own key and has no value left
	if err := json.Unmarshal([]byte(w.ManifestJson), &m); err != nil {
		t.Fatal(err)
	}
	env := m.Spec.Template.Spec.Containers[0].Env
	// going through the container's env vars
	for i, e := range env {
		// checking if it reads the key made for it
		if e.Value != nil || e.ValueFrom.SecretKeyRef.Key != keys[i+1] {
			t.Errorf("env %d %s reads %q, want %q", i, e.Name, e.ValueFrom.SecretKeyRef.Key, keys[i+1])
		}
	}
	// checking the copy command picks each of the two TOKENs by its place, and a name used once by its name
	jq := `.spec.template.spec.containers[] | select(.name == "api") | .env[] | select(.name == "TOKEN")`
	if ms.keys[2].source != "["+jq+"][0] | .value" || ms.keys[3].source != "["+jq+"][1] | .value" {
		t.Errorf("sources = %q, %q", ms.keys[2].source, ms.keys[3].source)
	}
	// checking the name with other characters is read by its own name
	if ms.keys[4].source != `.spec.template.spec.containers[] | select(.name == "api") | .env[] | select(.name == "db:pass word") | .value` {
		t.Errorf("source = %q", ms.keys[4].source)
	}
}

// validKeyShape matches a valid Secret key
var validKeyShape = regexp.MustCompile(`^[-._a-zA-Z0-9]{1,253}$`)

// check that keyNames gives valid keys that dont repeat, even when a prefixed name matches another env var, a name is too long, or it starts with ..
func TestKeyNames(t *testing.T) {
	long := strings.Repeat("A", 300)
	values := []redact.MovedValue{
		{List: "containers", Container: "api", Env: "TOKEN"},
		{List: "containers", Container: "web", Env: "TOKEN"},
		{List: "containers", Container: "web", Env: "api.TOKEN"},
		{List: "containers", Container: "api", Env: long},
		{List: "containers", Container: "api", Env: "..x"},
		{List: "containers", Container: "api", Field: "args", Index: 0},
		{List: "containers", Container: "web", Env: "api.args.0"},
	}
	// invoking keyNames, its defined in movesecrets.go
	keys := keyNames(values)
	seen := map[string]bool{}
	// going through the keys
	for i, k := range keys {
		// checking if its a valid key not used before
		if !validKeyShape.MatchString(k) || seen[k] || k == "." || strings.HasPrefix(k, "..") {
			t.Errorf("key %d = %q is invalid or used twice, all %q", i, k, keys)
		}
		seen[k] = true
	}
	// checking a name used once keeps its own key
	if keys[4] != "_..x" {
		t.Errorf("key for ..x = %q", keys[4])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
