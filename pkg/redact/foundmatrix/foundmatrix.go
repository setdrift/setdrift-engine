// Package foundmatrix holds every way a reported value can move between the report and a later capture, for the engine's tests and the platform's to run the same cases
// the values are fakes, made at run time, a short plain one a detector misses and a long random-looking one
package foundmatrix

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fake keys shaped like an ID, names redact shows as stand-ins, their first digit sets their order, put together at run time so no scanner reads them as keys
var (
	idKey1 = "1a2b3c4d" + "5e6f7081"
	idKey5 = "5a2b3c4d" + "5e6f7085"
)

// SecretLookingKeys are the fake ID-shaped keys the cases use, a record must never name one
var SecretLookingKeys = []string{idKey1, idKey5}

// Case is one way a value moves, V in the manifests standing for the value and V2 for it rotated
type Case struct {
	Name string
	// Reported is the manifest the customer reported from, Captured the one captured later
	Reported, Captured string
	// Keys are the field's steps in Reported, as diff gives them
	Keys []string
	// Kept are values that must stay when the value is marked, the ones around it
	Kept []string
}

// Cases gives back every way a value can move
func Cases() []Case {
	return []Case{
		{"an arg inserted before it", `{"args":["--password","V","--color","teal"]}`,
			`{"args":["--verbose","--password","V","--color","teal"]}`, []string{"f:args", "i:1"}, []string{"--verbose", "--password", "teal"}},
		{"an arg deleted before it", `{"args":["--verbose","--password","V","--color","teal"]}`,
			`{"args":["--password","V","--color","teal"]}`, []string{"f:args", "i:2"}, []string{"--password", "teal"}},
		{"the args reordered", `{"args":["--password","V","--color","teal"]}`,
			`{"args":["--color","teal","--password","V"]}`, []string{"f:args", "i:1"}, []string{"--password", "teal"}},
		{"the list shrunk past it", `{"args":["--color","teal","--password","V"]}`,
			`{"args":["--password","V"]}`, []string{"f:args", "i:3"}, []string{"--password"}},
		{"the value rotated in place", `{"args":["--password","V","--color","teal"]}`,
			`{"args":["--password","V2","--color","teal"]}`, []string{"f:args", "i:1"}, []string{"--password", "teal"}},
		{"a named item inserted before it", `{"items":[{"name":"db","value":"V"}]}`,
			`{"items":[{"name":"color","value":"teal"},{"name":"db","value":"V"}]}`, []string{"f:items", "i:0", "f:value"}, []string{"teal", "db"}},
		{"an unnamed item inserted before it", `{"items":[{"value":"V"}]}`,
			`{"items":[{"value":"teal"},{"value":"V"}]}`, []string{"f:items", "i:0", "f:value"}, nil},
		{"an env item inserted before it", `{"env":[{"name":"` + idKey5 + `","value":"V"}]}`,
			`{"env":[{"name":"` + idKey1 + `","value":"teal"},{"name":"` + idKey5 + `","value":"V"}]}`, []string{"f:env", "n:" + idKey5, "f:value"}, []string{"teal"}},
		{"a stand-in then an index", `{"spec":{"` + idKey5 + `":["V","x"],"color":"teal"}}`,
			`{"spec":{"` + idKey1 + `":["teal"],"` + idKey5 + `":["x","V"],"color":"teal"}}`, []string{"f:spec", "f:" + idKey5, "i:0"}, []string{"teal"}},
		{"a key added before a stand-in", `{"data":{"color":"teal","` + idKey5 + `":"V"}}`,
			`{"data":{"` + idKey1 + `":"teal","color":"teal","` + idKey5 + `":"V"}}`, []string{"f:data", "f:" + idKey5}, []string{"teal"}},
		{"the value moved to another key", `{"data":{"PASSWORD":"V","color":"teal"}}`,
			`{"data":{"DB_PASS":"V","color":"teal"}}`, []string{"f:data", "f:PASSWORD"}, []string{"teal"}},
	}
}

// Values gives back a fake value of each kind, by kind
func Values() map[string]string {
	sum := sha256.Sum256([]byte("acme-shop-fake"))
	return map[string]string{"low entropy": "pw1", "high entropy": hex.EncodeToString(sum[:])[:24]}
}

// Rotated is the value a case's V2 stands for
func Rotated(val string) string { return val + "-rotated" }

// Manifests gives back the case's manifests with val in them
func (c Case) Manifests(val string) (reported, captured string) {
	fill := func(m string) string { return strings.ReplaceAll(strings.ReplaceAll(m, "V2", Rotated(val)), "V", val) }
	return fill(c.Reported), fill(c.Captured)
}

// Moves tells if the value moved between the manifests, a value rotated in place hasnt
func (c Case) Moves() bool { return !strings.Contains(c.Captured, "V2") }

// Report gives back the value a customer reports against the manifest reported, its steps as ingest stores them, marked under key when key isnt nil
func (c Case) Report(reported string, key []byte) (agentprotocol.ReportedValue, error) {
	var root any
	if err := json.Unmarshal([]byte(reported), &root); err != nil {
		return agentprotocol.ReportedValue{}, err
	}
	steps := redact.ReportedKeys(root, c.Keys)
	v := agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: steps, Path: redact.RecordPath(root, c.Keys)}
	if key != nil {
		mark, ok := redact.MarkReported(reported, steps, key)
		if !ok {
			return v, fmt.Errorf("%s: the report couldnt be marked", c.Name)
		}
		v.Mark = mark
	}
	return v, nil
}

// Drifts tells if any of the report's steps can drift, an index or a stand-in
func Drifts(keys []string) bool {
	for _, k := range keys {
		if strings.HasPrefix(k, "i:") || strings.HasPrefix(k, "f:redacted-key") || strings.HasPrefix(k, "n:redacted-key") {
			return true
		}
	}
	return false
}

// Snapshot gives back a snapshot of the one ConfigMap the cases report on, its manifest m, its hash recorded
func Snapshot(m string) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m, Sha256: "x"}}}
}

// Problems gives back what is wrong with r once val was blanked: a form of the value left, a field blanked without a record of its own, a record path not in its one form or naming a secret-looking key
func Problems(r *snapshotv1alpha1.Resource, val string) []string {
	var out []string
	got := r.GetManifestJson()
	for _, v := range []string{val, Rotated(val)} {
		if strings.Contains(got, `"`+v+`"`) {
			out = append(out, "the reported value went out unblanked")
		}
	}
	if blanks := strings.Count(got, redact.Placeholder); len(r.GetRedactions()) != blanks {
		out = append(out, fmt.Sprintf("%d fields blanked, %d records", blanks, len(r.GetRedactions())))
	}
	seen := map[string]bool{}
	for _, red := range r.GetRedactions() {
		p := red.GetPath()
		if seen[p] {
			out = append(out, "two records share a path")
		}
		seen[p] = true
		if redact.SafePath(p) != p || strings.Contains(p, ".redacted-key") {
			out = append(out, "a record path isnt in its one form")
		}
		for _, k := range SecretLookingKeys {
			if strings.Contains(p, k) {
				out = append(out, "a record names a secret-looking key")
			}
		}
	}
	return out
}

// Unkept gives back the values of c.Kept that r doesnt hold
func (c Case) Unkept(r *snapshotv1alpha1.Resource) []string {
	var out []string
	for _, k := range c.Kept {
		if !strings.Contains(r.GetManifestJson(), `"`+k+`"`) {
			out = append(out, k)
		}
	}
	return out
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
