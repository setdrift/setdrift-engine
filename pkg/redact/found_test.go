// tests that a reported value is found again and blanked however it moved between the report and a later capture, with fake values only

package redact_test

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/redact/foundmatrix"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// foundKey gives back a mark key made at test time
func foundKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// check that every case that moves the value leaks through BlankReported alone, so each one tests drift
func TestFoundCasesDrift(t *testing.T) {
	for _, tc := range foundmatrix.Cases() {
		if !tc.Moves() {
			continue
		}
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			v, err := tc.Report(reported, nil)
			if err != nil {
				t.Fatal(err)
			}
			s := foundmatrix.Snapshot(captured)
			if _, err := redact.BlankReported(s, []agentprotocol.ReportedValue{v}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(s.GetResources()[0].GetManifestJson(), val) {
				t.Errorf("%s, %s: blanked by its steps alone, the case doesnt test drift", tc.Name, kind)
			}
		}
	}
}

// check that a marked value is found wherever it moved, the values around it kept, and that the agent, ingest on receipt and the rewrite give the same bytes
func TestFoundMarked(t *testing.T) {
	key := foundKey(t)
	for _, tc := range foundmatrix.Cases() {
		for kind, val := range foundmatrix.Values() {
			name := tc.Name + ", " + kind
			reported, captured := tc.Manifests(val)
			v, err := tc.Report(reported, key)
			if err != nil {
				t.Fatal(err)
			}
			agentSide := foundmatrix.Snapshot(captured)
			stored := proto.Clone(agentSide).(*snapshotv1alpha1.Snapshot)
			if n, err := redact.BlankFound(agentSide, []agentprotocol.ReportedValue{v}, key); err != nil || n == 0 {
				t.Errorf("%s: blanked %d, %v", name, n, err)
				continue
			}
			r := agentSide.GetResources()[0]
			for _, p := range foundmatrix.Problems(r, val) {
				t.Errorf("%s: %s", name, p)
			}
			for _, k := range tc.Unkept(r) {
				t.Errorf("%s: %s was blanked though the value was found", name, k)
			}
			// ingest on receipt blanks the agent's upload again, and changes nothing
			again := proto.Clone(agentSide).(*snapshotv1alpha1.Snapshot)
			if n, err := redact.BlankFound(again, []agentprotocol.ReportedValue{v}, key); err != nil || n != 0 || !proto.Equal(again, agentSide) {
				t.Errorf("%s: blanking the agent's upload again changed %d fields", name, n)
			}
			// the rewrite blanks a stored copy that wasnt blanked, the same bytes and hash
			if _, err := redact.BlankResourceFound(stored.GetResources()[0], v, key); err != nil {
				t.Fatal(err)
			}
			if b := stored.GetResources()[0]; r.GetSha256() != b.GetSha256() || r.GetManifestJson() != b.GetManifestJson() {
				t.Errorf("%s: the agent's and the rewrite's copies differ", name)
			}
		}
	}
}

// check that with no mark, no key or the wrong key, every case whose steps can drift is blanked, its whole container, a record for each field
func TestFoundUnmarkedFailsClosed(t *testing.T) {
	key := foundKey(t)
	for _, tc := range foundmatrix.Cases() {
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			marked, err := tc.Report(reported, key)
			if err != nil {
				t.Fatal(err)
			}
			if !foundmatrix.Drifts(marked.Keys) {
				// a plain key that moved is found by its mark alone, with none its steps never reach it
				continue
			}
			unmarked := marked
			unmarked.Mark = nil
			for how, run := range map[string]func(*snapshotv1alpha1.Snapshot) (int, error){
				"no mark": func(s *snapshotv1alpha1.Snapshot) (int, error) {
					return redact.BlankFound(s, []agentprotocol.ReportedValue{unmarked}, key)
				},
				"no key": func(s *snapshotv1alpha1.Snapshot) (int, error) {
					return redact.BlankFound(s, []agentprotocol.ReportedValue{marked}, nil)
				},
				"a wrong key": func(s *snapshotv1alpha1.Snapshot) (int, error) {
					return redact.BlankFound(s, []agentprotocol.ReportedValue{marked}, foundKey(t))
				},
			} {
				s := foundmatrix.Snapshot(captured)
				if _, err := run(s); err != nil {
					t.Fatal(err)
				}
				for _, p := range foundmatrix.Problems(s.GetResources()[0], val) {
					t.Errorf("%s, %s, %s: %s", tc.Name, kind, how, p)
				}
			}
		}
	}
}

// check that steps that cant drift blank just the field, and a field gone with its value blanks nothing
func TestFoundPlainSteps(t *testing.T) {
	key := foundKey(t)
	m := `{"data":{"color":"teal","1a2b3c4d5e6f7081":"fake-acme-other"}}`
	tc := foundmatrix.Case{Name: "plain", Keys: []string{"f:data", "f:color"}}
	v, err := tc.Report(m, key)
	if err != nil {
		t.Fatal(err)
	}
	s := foundmatrix.Snapshot(m)
	n, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key)
	if err != nil || n != 1 || !strings.Contains(s.GetResources()[0].GetManifestJson(), "fake-acme-other") {
		t.Fatalf("plain steps blanked %d: %v", n, err)
	}
	s = foundmatrix.Snapshot(`{"data":{"1a2b3c4d5e6f7081":"fake-acme-other"}}`)
	if n, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil || n != 0 {
		t.Fatalf("a gone field blanked %d: %v", n, err)
	}
}

// check that a mark holds no form of the value or its flag, and a key never prints
func TestMarkHidesValue(t *testing.T) {
	key := foundKey(t)
	tc := foundmatrix.Case{Name: "flag", Keys: []string{"f:args", "i:1"}}
	v, err := tc.Report(`{"args":["--password","pw1"]}`, key)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil || strings.Contains(string(b), "pw1") || strings.Contains(string(b), "--password") {
		t.Fatalf("the mark holds the value or its flag")
	}
	k := agentprotocol.MarkKey(key)
	for _, s := range []string{k.String(), k.GoString()} {
		if strings.Contains(s, hex.EncodeToString(key)) || s != "(mark key)" {
			t.Fatalf("the key printed")
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
