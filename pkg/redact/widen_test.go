// tests that a reported value is blanked when the keys, items or list around it change between the report and a later capture, with fake values only

package redact

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fake keys shaped like an ID, the names SiblingLabels shows as stand-ins, their first digit sets their order, and a fake arg value of that shape
const (
	wk0  = "0a1b2c3d4e5f6071"
	wk1  = "1a2b3c4d5e6f7081"
	wk5  = "5a2b3c4d5e6f7085"
	wk9  = "9a2b3c4d5e6f7089"
	wArg = "4f9a2c7e1b3d5f6a8c0e"
)

// widenCases are a manifest as reported, the field reported in it, and the manifest captured later with what was around it changed
var widenCases = []struct {
	name, reported, captured, leak string
	keys                           []string
}{
	{"a key added before it", `{"data":{"color":"teal","` + wk5 + `":"fake-acme-reported"}}`,
		`{"data":{"` + wk1 + `":"fake-acme-other","color":"teal","` + wk5 + `":"fake-acme-reported"}}`, "fake-acme-reported", []string{"f:data", "f:" + wk5}},
	{"a key removed before it", `{"data":{"` + wk1 + `":"fake-acme-other","` + wk5 + `":"fake-acme-reported"}}`,
		`{"data":{"color":"teal","` + wk5 + `":"fake-acme-reported"}}`, "fake-acme-reported", []string{"f:data", "f:" + wk5}},
	{"a key renamed past it", `{"data":{"` + wk1 + `":"fake-acme-other","` + wk5 + `":"fake-acme-reported"}}`,
		`{"data":{"` + wk5 + `":"fake-acme-reported","` + wk9 + `":"fake-acme-other"}}`, "fake-acme-reported", []string{"f:data", "f:" + wk5}},
	{"the reported key renamed", `{"data":{"color":"teal","` + wk5 + `":"fake-acme-reported"}}`,
		`{"data":{"` + wk0 + `":"fake-acme-other","color":"teal","` + wk9 + `":"fake-acme-reported"}}`, "fake-acme-reported", []string{"f:data", "f:" + wk5}},
	{"an env item added before it", `{"env":[{"name":"COLOR","value":"teal"},{"name":"` + wk5 + `","value":"fake-acme-reported"}]}`,
		`{"env":[{"name":"` + wk1 + `","value":"fake-acme-other"},{"name":"` + wk5 + `","value":"fake-acme-reported"},{"name":"COLOR","value":"teal"}]}`,
		"fake-acme-reported", []string{"f:env", "n:" + wk5, "f:value"}},
	{"a stand-in above the field", `{"spec":{"` + wk5 + `":{"value":"fake-acme-reported"},"color":"teal"}}`,
		`{"spec":{"` + wk1 + `":{"value":"fake-acme-other"},"` + wk5 + `":{"value":"fake-acme-reported"},"color":"teal"}}`, "fake-acme-reported", []string{"f:spec", "f:" + wk5, "f:value"}},
	{"an arg added before it", `{"args":["--token","` + wArg + `","--color","teal"]}`,
		`{"args":["--verbose","--token","` + wArg + `","--color","teal"]}`, wArg, []string{"f:args", "i:1"}},
	{"an arg removed before it", `{"args":["--token","` + wArg + `","--color","teal"]}`,
		`{"args":["` + wArg + `","--color","teal"]}`, wArg, []string{"f:args", "i:1"}},
	{"the args reordered", `{"args":["--token","` + wArg + `","--color","teal"]}`,
		`{"args":["--color","teal","--token","` + wArg + `"]}`, wArg, []string{"f:args", "i:1"}},
}

// widenSnapshot gives back a snapshot of one ConfigMap whose manifest is m, its hash recorded
func widenSnapshot(m string) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m, Sha256: "x"}}}
}

// widenReport gives back the value a customer reports against the manifest m, its steps as ingest stores them
func widenReport(t *testing.T, m string, keys []string) agentprotocol.ReportedValue {
	t.Helper()
	var root any
	if err := json.Unmarshal([]byte(m), &root); err != nil {
		t.Fatal(err)
	}
	steps := ReportedKeys(root, keys)
	if !mayDrift(steps) {
		t.Fatalf("the report holds no step that can drift: %d steps", len(steps))
	}
	return agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: steps, Path: stepPath(steps)}
}

// check that every case leaks through BlankReported alone, so each one tests drift
func TestDriftLeaksUnwidened(t *testing.T) {
	for _, tc := range widenCases {
		s := widenSnapshot(tc.captured)
		if _, err := BlankReported(s, []agentprotocol.ReportedValue{widenReport(t, tc.reported, tc.keys)}); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(s.GetResources()[0].GetManifestJson(), tc.leak) {
			t.Errorf("%s: blanked without widening, the case doesnt test drift", tc.name)
		}
	}
}

// check that widened, the reported value is blanked whatever changed around it, values that dont look secret are kept past the step as written, and no record names a secret-looking key
func TestDriftBlankedWidened(t *testing.T) {
	for _, tc := range widenCases {
		s := widenSnapshot(tc.captured)
		if _, err := BlankReportedWidened(s, []agentprotocol.ReportedValue{widenReport(t, tc.reported, tc.keys)}); err != nil {
			t.Fatal(err)
		}
		r := s.GetResources()[0]
		got := r.GetManifestJson()
		if strings.Contains(got, tc.leak) {
			t.Errorf("%s: the reported value went out unblanked", tc.name)
		}
		if tc.name != "the args reordered" && strings.Contains(tc.captured, `"teal"`) && !strings.Contains(got, `"teal"`) {
			t.Errorf("%s: a value that doesnt look secret was blanked", tc.name)
		}
		for _, red := range r.GetRedactions() {
			for _, key := range []string{wk0, wk1, wk5, wk9} {
				if strings.Contains(red.GetPath(), key) {
					t.Errorf("%s: a record names a secret-looking key", tc.name)
				}
			}
		}
	}
}

// check that the agent blanking a capture and the platform rewriting the stored copy one value at a time give the same manifests and hashes
func TestWidenedHashParity(t *testing.T) {
	for _, tc := range widenCases {
		values := []agentprotocol.ReportedValue{widenReport(t, tc.reported, tc.keys),
			{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:color"}, Path: "data.color"}}
		agentSide := widenSnapshot(tc.captured)
		stored := proto.Clone(agentSide).(*snapshotv1alpha1.Snapshot)
		if _, err := BlankReportedWidened(agentSide, values); err != nil {
			t.Fatal(err)
		}
		// the rewrite's way, each value against each matching object, as modules/ingest/rewrite blankAll does
		for _, v := range values {
			for _, r := range stored.GetResources() {
				if ReportedMatches(v, r) {
					if _, err := BlankResourceWidened(r, v.Keys, v.Path); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		a, b := agentSide.GetResources()[0], stored.GetResources()[0]
		if a.GetSha256() != b.GetSha256() || a.GetManifestJson() != b.GetManifestJson() || a.GetSha256() == "x" {
			t.Errorf("%s: the agent's and the rewrite's hashes differ", tc.name)
		}
	}
}

// check that steps that cant drift blank just the field, as BlankResource does
func TestWidenPlainSteps(t *testing.T) {
	s := widenSnapshot(`{"data":{"color":"teal","` + wk1 + `":"fake-acme-other"}}`)
	n, err := BlankReportedWidened(s, []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:color"}, Path: "data.color"}})
	if err != nil || n != 1 || !strings.Contains(s.GetResources()[0].GetManifestJson(), "fake-acme-other") {
		t.Fatalf("plain steps widened: %d %v", n, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
