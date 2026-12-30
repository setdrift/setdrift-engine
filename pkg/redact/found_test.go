// tests that a reported value is found again and blanked however it moved between the report and a later capture, with fake values only

package redact_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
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
			if f, err := redact.BlankFound(agentSide, []agentprotocol.ReportedValue{v}, key); err != nil || f.Fields == 0 {
				t.Errorf("%s: blanked %d, %v", name, f.Fields, err)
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
			if f, err := redact.BlankFound(again, []agentprotocol.ReportedValue{v}, key); err != nil || f.Fields != 0 || !proto.Equal(again, agentSide) {
				t.Errorf("%s: blanking the agent's upload again changed %d fields", name, f.Fields)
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

// check that with no mark a value is followed by its steps as written while they reach a string, as BlankReported blanks it, and its container is blanked only when they dont
func TestFoundUnmarked(t *testing.T) {
	key := foundKey(t)
	for _, tc := range foundmatrix.Cases() {
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			marked, err := tc.Report(reported, key)
			if err != nil {
				t.Fatal(err)
			}
			if !foundmatrix.Drifts(marked.Keys) {
				// a plain key that moved is found by its mark alone, with none its steps never reach it, as on main
				continue
			}
			unmarked := marked
			unmarked.Mark = nil
			for how, run := range map[string]func(*snapshotv1alpha1.Snapshot) (redact.Found, error){
				"no mark": func(s *snapshotv1alpha1.Snapshot) (redact.Found, error) {
					return redact.BlankFound(s, []agentprotocol.ReportedValue{unmarked}, key)
				},
			} {
				name := tc.Name + ", " + kind + ", " + how
				s := foundmatrix.Snapshot(captured)
				f, err := run(s)
				if err != nil {
					t.Fatal(err)
				}
				// the steps as written, the way main blanked every reported value
				main := foundmatrix.Snapshot(captured)
				if _, err := redact.BlankReported(main, []agentprotocol.ReportedValue{unmarked}); err != nil {
					t.Fatal(err)
				}
				got, old := s.GetResources()[0], main.GetResources()[0]
				if reachesString(t, captured, unmarked.Keys) {
					if got.GetManifestJson() != old.GetManifestJson() || got.GetSha256() != old.GetSha256() || len(f.Fallbacks) != 0 {
						t.Errorf("%s: steps that reach a string werent followed as written: %s", name, got.GetManifestJson())
					}
					continue
				}
				// steps that reach nothing, or no string, blank the strings of the container, with a fallback naming it
				for _, p := range foundmatrix.Problems(got, val) {
					t.Errorf("%s: %s", name, p)
				}
				if len(f.Fallbacks) == 0 || f.Fallbacks[0].Reason != redact.FallbackUnmarked {
					t.Errorf("%s: no fallback named the container: %+v", name, f.Fallbacks)
				}
			}
		}
	}
}

// check that a mark that cant be used is never matched, whatever made it so, and every drifting step blanks its container with the reason, fail closed: no key, a key of the wrong length, another key than the one that made it, a mark with no check, a hash that isnt one, anchors that dont match the steps, and an empty mark
func TestFoundMarkUnusableFailsClosed(t *testing.T) {
	key := foundKey(t)
	empty, ok := redact.EmptyMark(key)
	if !ok {
		t.Fatal("no empty mark")
	}
	for _, tc := range foundmatrix.Cases() {
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			marked, err := tc.Report(reported, key)
			if err != nil {
				t.Fatal(err)
			}
			with := func(change func(m *agentprotocol.ReportedMark)) agentprotocol.ReportedValue {
				v := marked
				m := *marked.Mark
				m.Anchors = slices.Clone(m.Anchors)
				change(&m)
				v.Mark = &m
				return v
			}
			for how, c := range map[string]struct {
				v      agentprotocol.ReportedValue
				key    []byte
				reason string
			}{
				"no key":           {marked, nil, redact.FallbackMarkUnverifiable},
				"a short key":      {marked, key[:16], redact.FallbackMarkUnverifiable},
				"another key":      {marked, foundKey(t), redact.FallbackMarkUnverifiable},
				"no check":         {with(func(m *agentprotocol.ReportedMark) { m.Check = "" }), key, redact.FallbackMarkUnverifiable},
				"a hash that isnt": {with(func(m *agentprotocol.ReportedMark) { m.Sum = "not-a-hash" }), key, redact.FallbackMarkMalformed},
				"anchors too few":  {with(func(m *agentprotocol.ReportedMark) { m.Anchors = []string{""} }), key, redact.FallbackMarkMalformed},
				"an anchor that isnt": {with(func(m *agentprotocol.ReportedMark) {
					m.Anchors = make([]string, len(marked.Keys))
					m.Anchors[len(m.Anchors)-1] = "x"
				}), key, redact.FallbackMarkMalformed},
				"an empty mark": {with(func(m *agentprotocol.ReportedMark) { *m = *empty }), key, redact.FallbackMarkEmpty},
			} {
				name := tc.Name + ", " + kind + ", " + how
				s := foundmatrix.Snapshot(captured)
				f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{c.v}, c.key)
				if err != nil {
					t.Fatal(err)
				}
				for _, p := range foundmatrix.Problems(s.GetResources()[0], val) {
					t.Errorf("%s: %s", name, p)
				}
				if len(f.Fallbacks) == 0 {
					t.Errorf("%s: no fallback", name)
				}
				for _, fb := range f.Fallbacks {
					if fb.Reason != c.reason {
						t.Errorf("%s: fallback %s, want %s", name, fb.Reason, c.reason)
					}
				}
			}
		}
	}
}

// reachesString tells if keys reach a string in the manifest m as written, the field BlankReported blanks held a string
func reachesString(t *testing.T, m string, keys []string) bool {
	t.Helper()
	probe := foundmatrix.Snapshot(m)
	if _, err := redact.BlankReported(probe, []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: keys, Path: "x"}}); err != nil {
		t.Fatal(err)
	}
	var before, after any
	if json.Unmarshal([]byte(m), &before) != nil || json.Unmarshal([]byte(probe.GetResources()[0].GetManifestJson()), &after) != nil {
		t.Fatal("not JSON")
	}
	return blankedString(before, after)
}

// blankedString tells if after holds the placeholder where before held another string
func blankedString(before, after any) bool {
	switch a := after.(type) {
	case map[string]any:
		b, _ := before.(map[string]any)
		for k := range a {
			if blankedString(b[k], a[k]) {
				return true
			}
		}
	case []any:
		b, _ := before.([]any)
		for i := range a {
			if i < len(b) && blankedString(b[i], a[i]) {
				return true
			}
		}
	case string:
		s, ok := before.(string)
		return ok && a == redact.Placeholder && s != redact.Placeholder
	}
	return false
}

// check that an unmarked value on an object that didnt change gives byte for byte what main gave, the manifest, its hash and its records, so a deploy moves no hash
func TestFoundUnmarkedUnchangedLikeMain(t *testing.T) {
	key := foundKey(t)
	manifests := []struct {
		m    string
		keys []string
	}{
		{`{"env":[{"name":"DB_PASS","value":"pw1"},{"name":"LOG","value":"info"},{"name":"PORT","value":"8080"}]}`, []string{"f:env", "i:0", "f:value"}},
		{`{"ports":[{"containerPort":8080,"name":"pw1"}]}`, []string{"f:ports", "i:0", "f:name"}},
	}
	for _, tc := range foundmatrix.Cases() {
		for _, val := range foundmatrix.Values() {
			reported, _ := tc.Manifests(val)
			manifests = append(manifests, struct {
				m    string
				keys []string
			}{reported, tc.Keys})
		}
	}
	for _, c := range manifests {
		v, err := foundmatrix.Case{Keys: c.keys}.Report(c.m, nil)
		if err != nil {
			t.Fatal(err)
		}
		found, main := foundmatrix.Snapshot(c.m), foundmatrix.Snapshot(c.m)
		f, err := redact.BlankFound(found, []agentprotocol.ReportedValue{v}, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := redact.BlankReported(main, []agentprotocol.ReportedValue{v}); err != nil {
			t.Fatal(err)
		}
		a, b := found.GetResources()[0], main.GetResources()[0]
		if !proto.Equal(a, b) || f.Fields != 1 || len(f.Fallbacks) != 0 {
			t.Errorf("%s: unmarked and unchanged differs from main:\n  %s %v\n  %s %v", c.m, a.GetManifestJson(), a.GetRedactions(), b.GetManifestJson(), b.GetRedactions())
		}
	}
}

// check that two values reported in one object blank the same bytes from the agent, ingest on receipt and the rewrite, in either order, only their two fields, and blanking again changes nothing
func TestFoundPairsOrder(t *testing.T) {
	key := foundKey(t)
	for _, p := range foundmatrix.Pairs() {
		vs, err := p.Report(key)
		if err != nil {
			t.Fatal(err)
		}
		_, captured := p.Manifests()
		var want *snapshotv1alpha1.Resource
		for order, list := range map[string][]agentprotocol.ReportedValue{"a, b": {vs[0], vs[1]}, "b, a": {vs[1], vs[0]}} {
			name := p.Name + ", " + order
			// the agent, before it sends
			agentSide := foundmatrix.Snapshot(captured)
			if _, err := redact.BlankFound(agentSide, list, key); err != nil {
				t.Fatal(err)
			}
			r := agentSide.GetResources()[0]
			for _, problem := range p.Check(r) {
				t.Errorf("%s: %s: %s", name, problem, r.GetManifestJson())
			}
			if want == nil {
				want = r
			} else if !proto.Equal(want, r) {
				t.Errorf("%s: the order changed the bytes:\n  %s\n  %s", name, want.GetManifestJson(), r.GetManifestJson())
			}
			// ingest on receipt, an agent that didnt blank, and the rewrite of a stored copy, one object with both values
			for _, side := range []string{"ingest on receipt", "the rewrite"} {
				stored := foundmatrix.Snapshot(captured).GetResources()[0]
				if _, err := redact.BlankObjectFound(stored, list, key); err != nil {
					t.Fatal(err)
				}
				if !proto.Equal(stored, r) {
					t.Errorf("%s: %s differs from the agent", name, side)
				}
			}
			// ingest blanking the agent's upload again, in the other order too
			for _, again := range [][]agentprotocol.ReportedValue{list, {list[1], list[0]}} {
				up := proto.Clone(agentSide).(*snapshotv1alpha1.Snapshot)
				if f, err := redact.BlankFound(up, again, key); err != nil || f.Fields != 0 || !proto.Equal(up, agentSide) {
					t.Errorf("%s: blanking the agent's upload again changed %d fields: %s", name, f.Fields, up.GetResources()[0].GetManifestJson())
				}
			}
		}
	}
}

// check when a container is blanked whole and when it isnt: a value removed leaves the rest, a number or a bool is never blanked, a label map is left, and each fallback is named with its container and reason
func TestFoundFallbacks(t *testing.T) {
	key := foundKey(t)
	idKey := "1a2b3c4d" + "5e6f7081"
	cases := []struct {
		name, reported, captured string
		keys                     []string
		// want is the manifest blanked, reason and path the one fallback, empty for none
		want, reason, path string
	}{
		{"the flag and its value removed", `{"args":["--password","pw1","--color","teal","--port","8080"]}`, `{"args":["--color","teal","--port","8080"]}`,
			[]string{"f:args", "i:1"}, `{"args":["--color","teal","--port","8080"]}`, "", ""},
		{"a stand-in key removed beside a number", `{"spec":{"` + idKey + `":"pw1","replicas":3,"color":"teal"}}`, `{"spec":{"replicas":3,"color":"teal"}}`,
			[]string{"f:spec", "f:" + idKey}, `{"spec":{"replicas":3,"color":"teal"}}`, "", ""},
		{"an env item renamed and rotated", `{"env":[{"name":"DB_PASS","value":"pw1"},{"name":"LOG","value":"info"}]}`, `{"env":[{"name":"LOG","value":"info"},{"name":"DATABASE_PASS","value":"pw2"}]}`,
			[]string{"f:env", "i:0", "f:value"}, `{"env":[{"name":"LOG","value":"info"},{"name":"DATABASE_PASS","value":"pw2"}]}`, "", ""},
		{"an env item renamed, the value kept", `{"env":[{"name":"DB_PASS","value":"pw1"},{"name":"LOG","value":"info"}]}`, `{"env":[{"name":"LOG","value":"info"},{"name":"DATABASE_PASS","value":"pw1"}]}`,
			[]string{"f:env", "i:0", "f:value"}, `{"env":[{"name":"LOG","value":"SETDRIFT_REDACTED"},{"name":"DATABASE_PASS","value":"SETDRIFT_REDACTED"}]}`, redact.FallbackAnchorGone, "env"},
		{"an unnamed item inserted, numbers and bools beside it", `{"items":[{"value":"pw1","weight":5,"on":true}]}`, `{"items":[{"value":"teal","weight":7,"on":false},{"value":"pw1","weight":5,"on":true}]}`,
			[]string{"f:items", "i:0", "f:value"}, `{"items":[{"on":false,"value":"SETDRIFT_REDACTED","weight":7},{"on":true,"value":"SETDRIFT_REDACTED","weight":5}]}`, redact.FallbackValueChanged, "items"},
		{"a sidecar injected before it", `{"containers":[{"name":"web","args":["--password","pw1"]}]}`, `{"containers":[{"name":"istio-proxy","args":["proxy","--password","x"]},{"name":"web","args":["-v","--password","pw1"]}]}`,
			[]string{"f:containers", "i:0", "f:args", "i:1"}, `{"containers":[{"args":["proxy","--password","x"],"name":"istio-proxy"},{"args":["-v","--password","SETDRIFT_REDACTED"],"name":"web"}]}`, "", ""},
		{"a template label's stand-in removed", `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","` + idKey + `":"pw1"}}}}}`,
			`{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"}}}}}`,
			[]string{"f:spec", "f:template", "f:metadata", "f:labels", "f:" + idKey}, `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"}}}}}`, "", ""},
		{"a template label's value moved to another label", `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","` + idKey + `":"pw1"}}}}}`,
			`{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","copy":"pw1"}}}}}`,
			[]string{"f:spec", "f:template", "f:metadata", "f:labels", "f:" + idKey}, `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","copy":"SETDRIFT_REDACTED"}}}}}`,
			redact.FallbackLabelsKept, "spec.template.metadata.labels"},
	}
	for _, tc := range cases {
		v, err := foundmatrix.Case{Keys: tc.keys}.Report(tc.reported, key)
		if err != nil {
			t.Fatal(err)
		}
		s := foundmatrix.Snapshot(tc.captured)
		f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key)
		if err != nil {
			t.Fatal(err)
		}
		r := s.GetResources()[0]
		if got := r.GetManifestJson(); !sameJSON(t, got, tc.want) {
			t.Errorf("%s: got %s, want %s", tc.name, got, tc.want)
		}
		if blanks := strings.Count(r.GetManifestJson(), redact.Placeholder); blanks != len(r.GetRedactions()) {
			t.Errorf("%s: %d fields blanked, %d records", tc.name, blanks, len(r.GetRedactions()))
		}
		switch {
		case tc.reason == "" && len(f.Fallbacks) != 0:
			t.Errorf("%s: a fallback where none was due: %+v", tc.name, f.Fallbacks)
		case tc.reason != "" && (len(f.Fallbacks) != 1 || f.Fallbacks[0].Reason != tc.reason || f.Fallbacks[0].Path != tc.path || f.Fallbacks[0].Kind != "ConfigMap"):
			t.Errorf("%s: fallbacks %+v, want one %s at %s", tc.name, f.Fallbacks, tc.reason, tc.path)
		}
	}
}

// sameJSON tells if two manifests hold the same JSON, numbers as written
func sameJSON(t *testing.T, a, b string) bool {
	t.Helper()
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		t.Fatalf("not JSON: %s, %s", a, b)
	}
	return reflect.DeepEqual(x, y)
}

// check that a value is marked from the copy it was reported from, and blanks a later copy that drifted where marking the later copy would leave it
func TestFoundMarkedFromSource(t *testing.T) {
	key := foundKey(t)
	val := "fake-acme-" + "pw1secret"
	older := `{"args":["--password","` + val + `","--color","teal"]}`
	newer := `{"args":["--verbose","--password","` + val + `","--color","teal"]}`
	tc := foundmatrix.Case{Keys: []string{"f:args", "i:1"}}
	fromSource, err := tc.Report(older, key)
	if err != nil {
		t.Fatal(err)
	}
	// the steps as written in the newer copy reach the flag, its mark is the flag's
	fromNewer := fromSource
	if fromNewer.Mark, _ = redact.MarkReported(newer, fromSource.Keys, key); fromNewer.Mark.Sum == fromSource.Mark.Sum {
		t.Fatal("the newer copy reaches the same value, the test doesnt drift")
	}
	for _, body := range []string{older, newer} {
		s := foundmatrix.Snapshot(body)
		if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{fromSource}, key); err != nil {
			t.Fatal(err)
		}
		if got := s.GetResources()[0].GetManifestJson(); strings.Contains(got, val) || !strings.Contains(got, `"--password"`) {
			t.Errorf("marked from the source: %s", got)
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
	f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key)
	if err != nil || f.Fields != 1 || !strings.Contains(s.GetResources()[0].GetManifestJson(), "fake-acme-other") {
		t.Fatalf("plain steps blanked %d: %v", f.Fields, err)
	}
	s = foundmatrix.Snapshot(`{"data":{"1a2b3c4d5e6f7081":"fake-acme-other"}}`)
	if f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil || f.Fields != 0 {
		t.Fatalf("a gone field blanked %d: %v", f.Fields, err)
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
	list := agentprotocol.ReportedValues{Values: []agentprotocol.ReportedValue{v}, MarkKey: k}
	var logs bytes.Buffer
	slog.New(slog.NewTextHandler(&logs, nil)).Info("x", "key", k, "list", list)
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("x", "key", k, "list", list)
	alone, err := json.Marshal(struct{ K agentprotocol.MarkKey }{k})
	if err != nil {
		t.Fatal(err)
	}
	shown := []string{k.String(), k.GoString(), fmt.Sprintf("%v %s %x %X %d %q %+v %#v", k, k, k, k, k, k, list, list), logs.String(), string(alone)}
	for _, s := range shown {
		for _, form := range []string{string(key), hex.EncodeToString(key), base64.StdEncoding.EncodeToString(key), fmt.Sprint([]byte(key))[1:20]} {
			if strings.Contains(s, form) {
				t.Fatalf("the key printed: %s", s)
			}
		}
	}
	// the answer to the agent still carries it
	wire, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	var back agentprotocol.ReportedValues
	if err := json.Unmarshal(wire, &back); err != nil || !bytes.Equal(back.MarkKey, key) || len(back.Values) != 1 {
		t.Fatalf("the answer lost the key: %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
