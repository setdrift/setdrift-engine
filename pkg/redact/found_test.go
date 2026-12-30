// tests that a reported value is found again and blanked however it moved between the report and a later capture, with fake values only

package redact

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fake keys shaped like an ID, the names SiblingLabels shows as stand-ins, their first digit sets their order
const (
	fk1 = "1a2b3c4d5e6f7081"
	fk5 = "5a2b3c4d5e6f7085"
)

// foundValues are a value of each kind, one a detector misses because its short and plain, one long and random, both made at test time
func foundValues() map[string]string {
	sum := sha256.Sum256([]byte("acme-shop-fake"))
	return map[string]string{"low entropy": "pw1", "high entropy": hex.EncodeToString(sum[:])[:24]}
}

// foundCases are every way a value can move: the manifest as reported, the field's steps there, and the manifest captured later, V standing for the value
// kept are values that must stay when the value is marked, exact says the marked value is found without blanking its container
var foundCases = []struct {
	name, reported, captured string
	keys, kept               []string
}{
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
	{"an env item inserted before it", `{"env":[{"name":"` + fk5 + `","value":"V"}]}`,
		`{"env":[{"name":"` + fk1 + `","value":"teal"},{"name":"` + fk5 + `","value":"V"}]}`, []string{"f:env", "n:" + fk5, "f:value"}, []string{"teal"}},
	{"a stand-in then an index", `{"spec":{"` + fk5 + `":["V","x"],"color":"teal"}}`,
		`{"spec":{"` + fk1 + `":["teal"],"` + fk5 + `":["x","V"],"color":"teal"}}`, []string{"f:spec", "f:" + fk5, "i:0"}, []string{"teal"}},
	{"a key added before a stand-in", `{"data":{"color":"teal","` + fk5 + `":"V"}}`,
		`{"data":{"` + fk1 + `":"teal","color":"teal","` + fk5 + `":"V"}}`, []string{"f:data", "f:" + fk5}, []string{"teal"}},
	{"the value moved to another key", `{"data":{"PASSWORD":"V","color":"teal"}}`,
		`{"data":{"DB_PASS":"V","color":"teal"}}`, []string{"f:data", "f:PASSWORD"}, []string{"teal"}},
}

// foundKey gives back a mark key made at test time
func foundKey(t *testing.T) []byte {
	t.Helper()
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		t.Fatal(err)
	}
	return k
}

// foundSnapshot gives back a snapshot of one ConfigMap whose manifest is m, its hash recorded
func foundSnapshot(m string) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m, Sha256: "x"}}}
}

// foundReport gives back the value a customer reports against m, its steps as ingest stores them, marked under key when key isnt nil
func foundReport(t *testing.T, m string, keys []string, key []byte) agentprotocol.ReportedValue {
	t.Helper()
	var root any
	if err := json.Unmarshal([]byte(m), &root); err != nil {
		t.Fatal(err)
	}
	steps := ReportedKeys(root, keys)
	v := agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: steps, Path: stepPath(steps)}
	if key != nil {
		mark, ok := MarkReported(m, steps, key)
		if !ok {
			t.Fatalf("the report couldnt be marked")
		}
		v.Mark = mark
	}
	return v
}

// checkBlanked checks no form of the value is left, each field blanked has one record, written one way, naming no secret-looking key
func checkBlanked(t *testing.T, name string, r *snapshotv1alpha1.Resource, values ...string) {
	t.Helper()
	got := r.GetManifestJson()
	for _, v := range values {
		if strings.Contains(got, `"`+v+`"`) {
			t.Errorf("%s: the reported value went out unblanked", name)
		}
	}
	blanks := strings.Count(got, Placeholder)
	if len(r.GetRedactions()) != blanks {
		t.Errorf("%s: %d fields blanked, %d records", name, blanks, len(r.GetRedactions()))
	}
	seen := map[string]bool{}
	for _, red := range r.GetRedactions() {
		p := red.GetPath()
		if seen[p] {
			t.Errorf("%s: two records share the path %s", name, p)
		}
		seen[p] = true
		if SafePath(p) != p || strings.Contains(p, ".redacted-key") {
			t.Errorf("%s: a record path isnt in its one form: %s", name, p)
		}
		for _, k := range []string{fk1, fk5} {
			if strings.Contains(p, k) {
				t.Errorf("%s: a record names a secret-looking key", name)
			}
		}
	}
}

// check that every way a value moves leaks through BlankReported alone, so each case tests drift
func TestFoundCasesDrift(t *testing.T) {
	for _, tc := range foundCases {
		if strings.Contains(tc.captured, "V2") {
			// a value rotated in place hasnt moved, its in the matrix for the anchor
			continue
		}
		for kind, val := range foundValues() {
			name := tc.name + ", " + kind
			s := foundSnapshot(strings.ReplaceAll(tc.captured, "V", val))
			v := foundReport(t, strings.ReplaceAll(tc.reported, "V", val), tc.keys, nil)
			if _, err := BlankReported(s, []agentprotocol.ReportedValue{v}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(s.GetResources()[0].GetManifestJson(), val) {
				t.Errorf("%s: blanked by its steps alone, the case doesnt test drift", name)
			}
		}
	}
}

// check that a marked value is found wherever it moved, the values around it kept, and that the agent, ingest on receipt and the rewrite give the same bytes
func TestFoundMarked(t *testing.T) {
	key := foundKey(t)
	for _, tc := range foundCases {
		for kind, val := range foundValues() {
			name := tc.name + ", " + kind
			captured := strings.ReplaceAll(strings.ReplaceAll(tc.captured, "V2", val+"-rotated"), "V", val)
			v := foundReport(t, strings.ReplaceAll(tc.reported, "V", val), tc.keys, key)
			agentSide := foundSnapshot(captured)
			stored := proto.Clone(agentSide).(*snapshotv1alpha1.Snapshot)
			n, err := BlankFound(agentSide, []agentprotocol.ReportedValue{v}, key)
			if err != nil || n == 0 {
				t.Errorf("%s: blanked %d, %v", name, n, err)
				continue
			}
			r := agentSide.GetResources()[0]
			checkBlanked(t, name, r, val, val+"-rotated")
			for _, k := range tc.kept {
				if !strings.Contains(r.GetManifestJson(), `"`+k+`"`) {
					t.Errorf("%s: %s was blanked though the value was found", name, k)
				}
			}
			// ingest on receipt blanks the agent's upload again, and changes nothing
			again := proto.Clone(agentSide).(*snapshotv1alpha1.Snapshot)
			if n, err := BlankFound(again, []agentprotocol.ReportedValue{v}, key); err != nil || n != 0 || !proto.Equal(again, agentSide) {
				t.Errorf("%s: blanking the agent's upload again changed %d fields", name, n)
			}
			// the rewrite blanks a stored copy that wasnt blanked, the same bytes and hash
			if _, err := BlankResourceFound(stored.GetResources()[0], v, key); err != nil {
				t.Fatal(err)
			}
			a, b := r, stored.GetResources()[0]
			if a.GetSha256() != b.GetSha256() || a.GetManifestJson() != b.GetManifestJson() {
				t.Errorf("%s: the agent's and the rewrite's copies differ", name)
			}
		}
	}
}

// check that with no mark, or no key, every drifting case is blanked, its whole container, with a record per field
func TestFoundUnmarkedFailsClosed(t *testing.T) {
	key := foundKey(t)
	for _, tc := range foundCases {
		for kind, val := range foundValues() {
			name := tc.name + ", " + kind
			captured := strings.ReplaceAll(strings.ReplaceAll(tc.captured, "V2", val+"-rotated"), "V", val)
			marked := foundReport(t, strings.ReplaceAll(tc.reported, "V", val), tc.keys, key)
			if !slicesDrift(marked.Keys) {
				// a plain key that moved is found by its mark alone, with none it was never reachable
				continue
			}
			for how, run := range map[string]func(*snapshotv1alpha1.Snapshot) (int, error){
				"no mark": func(s *snapshotv1alpha1.Snapshot) (int, error) {
					v := marked
					v.Mark = nil
					return BlankFound(s, []agentprotocol.ReportedValue{v}, key)
				},
				"no key": func(s *snapshotv1alpha1.Snapshot) (int, error) {
					return BlankFound(s, []agentprotocol.ReportedValue{marked}, nil)
				},
				"a wrong key": func(s *snapshotv1alpha1.Snapshot) (int, error) {
					return BlankFound(s, []agentprotocol.ReportedValue{marked}, foundKey(t))
				},
			} {
				s := foundSnapshot(captured)
				if _, err := run(s); err != nil {
					t.Fatal(err)
				}
				checkBlanked(t, name+", "+how, s.GetResources()[0], val, val+"-rotated")
			}
		}
	}
}

// slicesDrift tells if any step can drift
func slicesDrift(keys []string) bool {
	for _, k := range keys {
		if drifts(k) {
			return true
		}
	}
	return false
}

// check that steps that cant drift blank just the field and a value that cant be found blanks nothing more
func TestFoundPlainSteps(t *testing.T) {
	key := foundKey(t)
	m := `{"data":{"color":"teal","` + fk1 + `":"fake-acme-other"}}`
	v := foundReport(t, m, []string{"f:data", "f:color"}, key)
	s := foundSnapshot(m)
	n, err := BlankFound(s, []agentprotocol.ReportedValue{v}, key)
	if err != nil || n != 1 || !strings.Contains(s.GetResources()[0].GetManifestJson(), "fake-acme-other") {
		t.Fatalf("plain steps blanked %d: %v", n, err)
	}
	// the field gone and its value with it, nothing else is blanked
	s = foundSnapshot(`{"data":{"` + fk1 + `":"fake-acme-other"}}`)
	if n, err := BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil || n != 0 {
		t.Fatalf("a gone field blanked %d: %v", n, err)
	}
}

// check that a mark holds no form of the value and a key never prints
func TestMarkHidesValue(t *testing.T) {
	key := foundKey(t)
	v := foundReport(t, `{"args":["--password","pw1"]}`, []string{"f:args", "i:1"}, key)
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
