// tests moving a workload's redacted values into a Secret it reads them from

package kustomize

import (
	"encoding/json"
	"strings"
	"testing"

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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
