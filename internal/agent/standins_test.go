// tests that a reported value is blanked when the keys around it change between the report and a later capture, with fake values only

package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fake keys shaped like an ID, the names pkg/redact shows as stand-ins, their first digit sets their order
const (
	k0 = "0a1b2c3d4e5f6071"
	k1 = "1a2b3c4d5e6f7081"
	k5 = "5a2b3c4d5e6f7085"
	k9 = "9a2b3c4d5e6f7089"
)

// driftCases are a manifest as reported, the field reported in it, and the manifest captured later with its keys changed
var driftCases = []struct {
	name, reported, captured string
	keys                     []string
}{
	{"a key added before it", `{"data":{"color":"teal","` + k5 + `":"fake-acme-reported"}}`,
		`{"data":{"` + k1 + `":"fake-acme-other","color":"teal","` + k5 + `":"fake-acme-reported"}}`, []string{"f:data", "f:" + k5}},
	{"a key removed before it", `{"data":{"` + k1 + `":"fake-acme-other","` + k5 + `":"fake-acme-reported"}}`,
		`{"data":{"color":"teal","` + k5 + `":"fake-acme-reported"}}`, []string{"f:data", "f:" + k5}},
	{"a key renamed past it", `{"data":{"` + k1 + `":"fake-acme-other","` + k5 + `":"fake-acme-reported"}}`,
		`{"data":{"` + k5 + `":"fake-acme-reported","` + k9 + `":"fake-acme-other"}}`, []string{"f:data", "f:" + k5}},
	{"the reported key renamed", `{"data":{"color":"teal","` + k5 + `":"fake-acme-reported"}}`,
		`{"data":{"` + k0 + `":"fake-acme-other","color":"teal","` + k9 + `":"fake-acme-reported"}}`, []string{"f:data", "f:" + k5}},
	{"an env item added before it", `{"env":[{"name":"COLOR","value":"teal"},{"name":"` + k5 + `","value":"fake-acme-reported"}]}`,
		`{"env":[{"name":"` + k1 + `","value":"fake-acme-other"},{"name":"` + k5 + `","value":"fake-acme-reported"},{"name":"COLOR","value":"teal"}]}`,
		[]string{"f:env", "n:" + k5, "f:value"}},
	{"a stand-in above the field", `{"spec":{"` + k5 + `":{"value":"fake-acme-reported"},"color":"teal"}}`,
		`{"spec":{"` + k1 + `":{"value":"fake-acme-other"},"` + k5 + `":{"value":"fake-acme-reported"},"color":"teal"}}`, []string{"f:spec", "f:" + k5, "f:value"}},
}

// snapshotOf gives back a snapshot of one ConfigMap whose manifest is m
func snapshotOf(m string) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m}}}
}

// reportOf gives back the value a customer reports against the manifest m, its steps as ingest stores them, stand-ins for secret-looking names
func reportOf(t *testing.T, m string, keys []string) agentprotocol.ReportedValue {
	t.Helper()
	var root any
	if err := json.Unmarshal([]byte(m), &root); err != nil {
		t.Fatal(err)
	}
	steps := redact.ReportedKeys(root, keys)
	if !holdsStandIn(steps) {
		t.Fatalf("the report holds no stand-in: %v", steps)
	}
	return agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: steps, Path: pathOf(steps)}
}

// check that every case leaks with the steps resolved alone, so each one tests the drift
func TestStandInDriftLeaksUnwidened(t *testing.T) {
	for _, tc := range driftCases {
		s := snapshotOf(tc.captured)
		if _, err := redact.BlankReported(s, []agentprotocol.ReportedValue{reportOf(t, tc.reported, tc.keys)}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.GetResources()[0].GetManifestJson(), "fake-acme-reported") {
			t.Errorf("%s: blanked without widening, the case doesn't test drift", tc.name)
		}
	}
}

// check that with a stand-in step widened, the reported value is blanked whatever changed around it, and a value that doesnt look secret is kept
func TestStandInDriftBlanked(t *testing.T) {
	for _, tc := range driftCases {
		s := snapshotOf(tc.captured)
		values := []agentprotocol.ReportedValue{reportOf(t, tc.reported, tc.keys)}
		if _, err := redact.BlankReported(s, widenStandIns(s, values)); err != nil {
			t.Fatal(err)
		}
		r := s.GetResources()[0]
		got := r.GetManifestJson()
		if strings.Contains(got, "fake-acme-reported") {
			t.Errorf("%s: the reported value went out unblanked", tc.name)
		}
		if strings.Contains(tc.captured, `"teal"`) && !strings.Contains(got, `"teal"`) {
			t.Errorf("%s: a value that doesn't look secret was blanked", tc.name)
		}
		// checking the redaction records name no secret-looking key
		for _, red := range r.GetRedactions() {
			for _, key := range []string{k0, k1, k5, k9} {
				if strings.Contains(red.GetPath(), key) {
					t.Errorf("%s: a record names a secret-looking key: %s", tc.name, red.GetPath())
				}
			}
		}
	}
}

// check that a value without a stand-in step, or about another object, adds nothing
func TestWidenLeavesPlainSteps(t *testing.T) {
	s := snapshotOf(`{"data":{"color":"teal","password":"fake-acme-other"}}`)
	plain := []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:color"}, Path: "data.color"},
		{Kind: "ConfigMap", Namespace: "shop", Name: "other", Keys: []string{"f:data", "f:redacted-key"}, Path: "data.redacted-key"}}
	if got := widenStandIns(s, plain); len(got) != len(plain) {
		t.Fatalf("widened %d values to %d", len(plain), len(got))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
