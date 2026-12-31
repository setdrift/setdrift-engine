// tests that a reported value is found again and blanked however it moved between the report and a later capture, with fake values only

package redact_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/cryptotest"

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
		vals := foundmatrix.Values()
		for i, sv := range sepValues() {
			vals["separators "+strconv.Itoa(i)] = sv
		}
		for kind, val := range vals {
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
	cryptotest.SetGlobalRandom(t, 1)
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
	cryptotest.SetGlobalRandom(t, 1)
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

// check that a mark that cant be used is never matched, whatever made it so, and is never less safe than no mark: every field the value with no mark blanks is blanked, the value is gone from the object wherever it moved, the object's identity is kept, and one fallback names the object with the reason
func TestFoundMarkUnusableFailsClosed(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key, other := foundKey(t), foundKey(t)
	for _, tc := range foundmatrix.Cases() {
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			marked, err := tc.Report(reported, key)
			if err != nil {
				t.Fatal(err)
			}
			unusables, err := foundmatrix.Unusables(marked, key, other)
			if err != nil {
				t.Fatal(err)
			}
			// the value with no mark, the floor an unusable mark must never fall below
			unmarked := marked
			unmarked.Mark = nil
			floor := foundmatrix.Snapshot(captured)
			if _, err := redact.BlankFound(floor, []agentprotocol.ReportedValue{unmarked}, key); err != nil {
				t.Fatal(err)
			}
			for _, c := range unusables {
				name := tc.Name + ", " + kind + ", " + c.Name
				s := foundmatrix.Snapshot(captured)
				f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{c.Value}, c.Key)
				if err != nil {
					t.Fatal(err)
				}
				r := s.GetResources()[0]
				for _, p := range foundmatrix.Problems(r, val) {
					t.Errorf("%s: %s: %s", name, p, r.GetManifestJson())
				}
				if len(f.Fallbacks) != 1 || f.Fallbacks[0].Reason != c.Reason || f.Fallbacks[0].Path != redact.WholeObjectPath {
					t.Errorf("%s: fallbacks %+v, want one %s at %s", name, f.Fallbacks, c.Reason, redact.WholeObjectPath)
				}
				got := map[string]bool{}
				for _, red := range r.GetRedactions() {
					got[red.GetPath()] = true
				}
				for _, red := range floor.GetResources()[0].GetRedactions() {
					if !got[red.GetPath()] {
						t.Errorf("%s: %s is blanked with no mark, not with a mark that cant be used", name, red.GetPath())
					}
				}
				if before, after := metadataName(t, captured), metadataName(t, r.GetManifestJson()); before != after {
					t.Errorf("%s: the object's name %q became %q", name, before, after)
				}
				// blanking again, as ingest does an agent's upload, changes nothing
				again := proto.Clone(s).(*snapshotv1alpha1.Snapshot)
				if f, err := redact.BlankFound(again, []agentprotocol.ReportedValue{c.Value}, c.Key); err != nil || f.Fields != 0 || !proto.Equal(again, s) || len(f.Fallbacks) != 1 {
					t.Errorf("%s: blanking again changed %d fields, fallbacks %+v", name, f.Fields, f.Fallbacks)
				}
			}
		}
	}
}

// metadataName gives back the metadata.name of manifest m, empty for none
func metadataName(t *testing.T, m string) string {
	t.Helper()
	var o struct {
		Metadata struct {
			Name string `json:"name"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(m), &o); err != nil {
		t.Fatal(err)
	}
	return o.Metadata.Name
}

// check that an empty mark made under the key, the source gone, is followed exactly as no mark is, the same bytes and records, every fallback giving mark-empty and one at least, and one under another key cant be trusted and blanks the object
func TestFoundEmptyMarkLikeNoMark(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key, other := foundKey(t), foundKey(t)
	empty, ok := redact.EmptyMark(key)
	foreign, ok2 := redact.EmptyMark(other)
	if !ok || !ok2 {
		t.Fatal("no empty mark")
	}
	for _, tc := range foundmatrix.Cases() {
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			v, err := tc.Report(reported, nil)
			if err != nil {
				t.Fatal(err)
			}
			name := tc.Name + ", " + kind
			floor := foundmatrix.Snapshot(captured)
			nf, err := redact.BlankFound(floor, []agentprotocol.ReportedValue{v}, key)
			if err != nil {
				t.Fatal(err)
			}
			withEmpty := v
			withEmpty.Mark = empty
			s := foundmatrix.Snapshot(captured)
			f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{withEmpty}, key)
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(s, floor) || f.Fields != nf.Fields {
				t.Errorf("%s: an empty mark differs from no mark:\n  %s\n  %s", name, s.GetResources()[0].GetManifestJson(), floor.GetResources()[0].GetManifestJson())
			}
			if (f.Fields > 0 && len(f.Fallbacks) == 0) || len(f.Fallbacks) < len(nf.Fallbacks) {
				t.Errorf("%s: fallbacks %+v, no mark %+v", name, f.Fallbacks, nf.Fallbacks)
			}
			// nothing handled, nothing named
			if f.Fields == 0 && len(nf.Fallbacks) == 0 && !strings.Contains(captured, val) && len(f.Fallbacks) != 0 {
				t.Errorf("%s: a record for an empty mark that handled nothing: %+v", name, f.Fallbacks)
			}
			for _, fb := range f.Fallbacks {
				if fb.Reason != redact.FallbackMarkEmpty && fb.Reason != redact.FallbackLabelsKept {
					t.Errorf("%s: fallback %s", name, fb.Reason)
				}
			}
			// another key's empty mark cant be trusted
			withForeign := v
			withForeign.Mark = foreign
			u := foundmatrix.Snapshot(captured)
			uf, err := redact.BlankFound(u, []agentprotocol.ReportedValue{withForeign}, key)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range foundmatrix.Problems(u.GetResources()[0], val) {
				t.Errorf("%s, another key's empty mark: %s", name, p)
			}
			if len(uf.Fallbacks) != 1 || uf.Fallbacks[0].Reason != redact.FallbackMarkUnverifiable || uf.Fallbacks[0].Path != redact.WholeObjectPath {
				t.Errorf("%s, another key's empty mark: %+v", name, uf.Fallbacks)
			}
		}
	}
}

// shapeCase is a manifest the value V moved into from data.PASSWORD, as a token of a string, and what blanking it with a mark gives
type shapeCase struct{ name, captured, want string }

// shapeCases are the shapes a value takes in a string once moved, each found by its hash as a token, only its string blanked
func shapeCases() []shapeCase {
	in := func(name, s string) shapeCase {
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"ARGS": s, "color": "teal", "user": "admin"}})
		return shapeCase{name, string(b), `{"data":{"ARGS":"SETDRIFT_REDACTED","color":"teal","user":"admin"}}`}
	}
	return []shapeCase{
		in("joined to its flag", "--password=V"),
		in("inside a shell line", "run --user admin --password V"),
		in("a newline after it", "V\n"),
		in("in a URL", "postgres://admin:V@db/shop"),
		in("quoted single", "--password='V'"),
		in("quoted double", `--password="V"`),
		in("a quoted shell line", `sh -c 'mysql -u admin -p"V"'`),
		in("a URL query", "postgres://db/shop?password=V&sslmode=require"),
		in("a JDBC string", "jdbc:sqlserver://db;password=V;user=admin"),
		in("a comma list", "V,other"),
		in("a trailing semicolon", "export PW=V;"),
		in("in brackets", "[V]"),
		in("in parentheses", "(V)"),
		in("a short flag joined", "mysql -uadmin -pV"),
		in("JSON in a string", `{"db":{"password":"V","port":5432}}`),
		in("after a dot", "pre.V"),
		in("a sentence's period after it", "the password is V."),
		in("a pipe after it", "echo V|base64"),
		in("a comment after it", "password=V#prod"),
		in("a variable after it", "PW=V$X"),
		in("a plus after it", "V+suffix"),
		in("between bangs", "!V!"),
		in("in escaped quotes", `sh -c "mysql -p\"V\""`),
		in("a literal backslash-n after it", `printf 'pw=V\n'`),
		in("a literal backslash-t after it", `pw=V\tnext`),
		in("a tab after it", "V\tnext"),
		in("in braces", "{V}"),
		in("in angle brackets", "<V>"),
		in("an ampersand after it", "V&next=1"),
		in("a URL query, the value last", "https://shop/login?user=admin&password=V"),
		in("a percent-escaped URL", "https%3A%2F%2Fdb%2Fshop%3Fpassword%3DV%26sslmode%3Drequire"),
		in("an XML attribute", `<db password="V"/>`),
		in("a properties line", "spring.datasource.password: V"),
		in("Dockerfile ENV", "FROM alpine\nENV PW V\n"),
		in("a TOML line", "[db]\npassword = \"V\"\n"),
		in("a Bearer header", "Authorization: Bearer V"),
		{"JSON in an annotation", `{"metadata":{"annotations":{"cfg":"{\"password\":\"V\"}"}},"data":{"color":"teal"}}`,
			`{"metadata":{"annotations":{"cfg":"SETDRIFT_REDACTED"}},"data":{"color":"teal"}}`},
	}
}

// check that a mark that checks, whole, anchors alone or empty, and every mark that cant be used, never leaves a value at a path no mark blanks
// every foundmatrix case, every form change, the drift cases r3 built and every token shape: each path the value with no mark blanks is blanked with the mark too, no exceptions
func TestFoundMarkedNoLessThanNone(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key, other := foundKey(t), foundKey(t)
	cases := foundmatrix.Cases()
	// the value's form changed, joined to its flag, inside a shell line, a newline after it, the flag renamed too
	args := []string{"f:args", "i:3"}
	src := `{"args":["--user","admin","--password","V"]}`
	for _, c := range []struct{ name, captured string }{
		{"joined to its flag", `{"args":["--user","admin","--password=V"]}`},
		{"a newline after it", `{"args":["--user","admin","--password","V\n"]}`},
		{"the flag renamed, a newline after it", `{"args":["--user","admin","--pass","V\n"]}`},
		{"inside a shell line", `{"args":["-c","run --user admin --password V"]}`},
		{"in a URL", `{"args":["--user","admin","--db","postgres://admin:V@db/shop"]}`},
		{"the flag renamed, quoted", `{"args":["--user","admin","--pass","'V'"],"env":[{"name":"P","value":"V"}]}`},
		{"removed", `{"args":["--user","admin"]}`},
	} {
		cases = append(cases, foundmatrix.Case{Name: c.name, Reported: src, Captured: c.captured, Keys: args})
	}
	// the value found by its anchor, and a quoted copy at the path as written, which no mark blanks
	cases = append(cases,
		foundmatrix.Case{Name: "the args reordered, a quoted copy where it was", Reported: `{"args":["a","b","--password","V"]}`,
			Captured: `{"args":["--password","V","b","'V'"]}`, Keys: args},
		foundmatrix.Case{Name: "the env reordered, a quoted copy where it was", Reported: `{"env":[{"name":"A","value":"x"},{"name":"TOKEN","value":"V"}]}`,
			Captured: `{"env":[{"name":"TOKEN","value":"V"},{"name":"B","value":"token=\"V\""}]}`, Keys: []string{"f:env", "i:1", "f:value"}},
		foundmatrix.Case{Name: "a label key renamed, a copy elsewhere", Reported: `{"metadata":{"name":"web","labels":{"api-token":"V"}},"data":{"x":"V"}}`,
			Captured: `{"metadata":{"name":"web","labels":{"api-key":"pre.V"}},"data":{"x":"V"}}`, Keys: []string{"f:metadata", "f:labels", "f:api-token"}},
	)
	for _, sc := range shapeCases() {
		cases = append(cases, foundmatrix.Case{Name: "moved, " + sc.name, Reported: `{"data":{"PASSWORD":"V","color":"teal"}}`, Captured: sc.captured, Keys: []string{"f:data", "f:PASSWORD"}})
	}
	empty, _ := redact.EmptyMark(key)
	for _, tc := range cases {
		for kind, val := range foundmatrix.Values() {
			reported, captured := tc.Manifests(val)
			marked, err := tc.Report(reported, key)
			if err != nil {
				t.Fatal(err)
			}
			unmarked := marked
			unmarked.Mark = nil
			floor := foundmatrix.Snapshot(captured)
			if _, err := redact.BlankFound(floor, []agentprotocol.ReportedValue{unmarked}, key); err != nil {
				t.Fatal(err)
			}
			type state struct {
				v   agentprotocol.ReportedValue
				key []byte
			}
			states := map[string]state{"whole": {marked, key}}
			// the mark the platform makes again from a source it blanked, after the key changed
			if ao, ok := redact.MarkReported(strings.ReplaceAll(reported, val, redact.Placeholder), marked.Keys, key); ok {
				x := marked
				x.Mark = ao
				states["anchors alone"] = state{x, key}
			}
			e := marked
			e.Mark = empty
			states["empty"] = state{e, key}
			us, err := foundmatrix.Unusables(marked, key, other)
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range us {
				states["unusable, "+u.Name] = state{u.Value, u.Key}
			}
			for how, st := range states {
				name := tc.Name + ", " + kind + ", " + how
				s := foundmatrix.Snapshot(captured)
				if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{st.v}, st.key); err != nil {
					t.Fatal(err)
				}
				r := s.GetResources()[0]
				got := map[string]bool{}
				for _, red := range r.GetRedactions() {
					got[red.GetPath()] = true
				}
				// each path no mark blanks, checked one by one, never the manifest as a whole
				for _, red := range floor.GetResources()[0].GetRedactions() {
					if !got[red.GetPath()] {
						t.Errorf("%s: %s is blanked with no mark and left with it: %s", name, red.GetPath(), r.GetManifestJson())
					}
				}
				for _, p := range foundmatrix.Problems(r, val) {
					if how == "whole" {
						t.Errorf("%s: %s: %s", name, p, r.GetManifestJson())
					}
				}
			}
		}
	}
}

// check that a marked value whose form changed is found by its hash as a token of a string, each shape it takes, and only that string is blanked
func TestFoundMarkedByToken(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	val := "fake-acme-" + "pw1secret"
	tc := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}
	v, err := tc.Report(`{"data":{"PASSWORD":"`+val+`","color":"teal"}}`, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, sc := range shapeCases() {
		s := foundmatrix.Snapshot(strings.ReplaceAll(sc.captured, "V", val))
		f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, sc.want) || len(f.Fallbacks) != 0 {
			t.Errorf("%s: got %s %+v, want %s", sc.name, got, f.Fallbacks, sc.want)
		}
	}
}

// check that a value holding signs a split cuts at is still found whole: one with ; and , as a part of the narrow split, quoted or not, and one with a space as a leaf of JSON
func TestFoundMarkedByTokenSigns(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	for _, c := range []struct{ val, in string }{
		{"fake;acme,pw1", "PW=V"},
		{"fake;acme,pw1", "--password='V'"},
		{"fake;acme,pw1", "[V]"},
		{"fake acme pw1", `{"db":{"password":"V"}}`},
	} {
		v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(`{"data":{"PASSWORD":"`+c.val+`","color":"teal"}}`, key)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"ARGS": strings.ReplaceAll(c.in, "V", c.val), "color": "teal"}})
		s := foundmatrix.Snapshot(string(b))
		if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil {
			t.Fatal(err)
		}
		if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, `{"data":{"ARGS":"SETDRIFT_REDACTED","color":"teal"}}`) {
			t.Errorf("%q in %s: got %s", c.val, c.in, got)
		}
	}
}

// sepValues are real secret shapes that hold a sign a split cuts at: base64 with = padding, an AWS secret key's /, a password with : and @,
// and values with more signs than a span joins, 300 bytes as base64, like a one-line DER key, and a 64-character value with 6 slashes
func sepValues() []string {
	return []string{"c2VjcmV0dmFsdWUxMjM0NQ==", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "Fake:Acme@pw1", longBase64(300), "Fake/Acme/pw1/shop/Kq7Zp/Xw2Rt/Ue9Hb4NcVm1Gs8Yd3Fa6Jo0Pi5Ql2Ws9E"}
}

// longBase64 gives back n bytes made from a fixed seed as base64, the same on every run
func longBase64(n int) string {
	var b []byte
	for i := 0; len(b) < n; i++ {
		sum := sha256.Sum256([]byte("acme-shop-" + strconv.Itoa(i)))
		b = append(b, sum[:]...)
	}
	return base64.StdEncoding.EncodeToString(b[:n])
}

// check that the long sepValues hold more signs than a span joins, so they test the edge spans
func TestSepValuesLong(t *testing.T) {
	for _, v := range sepValues()[3:] {
		if n := strings.Count(v, "/") + strings.Count(v, "="); n < 6 {
			t.Errorf("%d-byte value holds %d signs, want 6 or more", len(v), n)
		}
	}
}

// check that a value holding = / : or @ is found by its spans in every token shape, and in the shapes a flag, a variable and a URL give
func TestFoundMarkedBySpans(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	extra := []string{"--password=V", "AWS_SECRET_ACCESS_KEY=V", "--secret V", "postgres://admin:V@db/shop", "export PW=\"V\"", "-pV"}
	for _, val := range sepValues() {
		v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(`{"data":{"PASSWORD":"`+val+`","color":"teal"}}`, key)
		if err != nil {
			t.Fatal(err)
		}
		var shapes []string
		for _, sc := range shapeCases() {
			shapes = append(shapes, sc.captured)
		}
		for _, in := range extra {
			b, _ := json.Marshal(map[string]any{"data": map[string]any{"ARGS": in, "color": "teal", "user": "admin"}})
			shapes = append(shapes, string(b))
		}
		for _, captured := range shapes {
			if strings.Contains(captured, "%3D") && strings.ContainsAny(val, "=/:@") {
				// the percent-escaped URL holds the value as written, not escaped, so a value with signs a URL escapes isnt in it as it would be
				continue
			}
			c := strings.ReplaceAll(captured, "V", val)
			s := foundmatrix.Snapshot(c)
			if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil {
				t.Fatal(err)
			}
			if got := s.GetResources()[0].GetManifestJson(); strings.Contains(got, val) {
				t.Errorf("%q in %s: left %s", val, captured, got)
			}
		}
	}
}

// check that a value holding double quotes, like concatenated or quoted list strings, is found inside a longer string with any number of parts
func TestFoundMarkedQuotedParts(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	for _, n := range []int{2, 6, 7, 8, 13, 40} {
		for _, sep := range []string{`":"`, `"/`, `"="`, `"@`} {
			// n parts, each fresh
			parts := make([]string, n)
			for i := range parts {
				parts[i] = "acme-fake-" + strings.ToLower(rand.Text()[:8])
			}
			val := strings.Join(parts, sep)
			m, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "color": "teal"}})
			v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(string(m), key)
			if err != nil {
				t.Fatal(err)
			}
			for _, in := range []string{"--password=V", "PW=V", "postgres://admin:V@db/shop", "export PW='V'", "--secret V"} {
				b, _ := json.Marshal(map[string]any{"data": map[string]any{"ARGS": strings.ReplaceAll(in, "V", val), "color": "teal"}})
				s := foundmatrix.Snapshot(string(b))
				if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil {
					t.Fatal(err)
				}
				if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, `{"data":{"ARGS":"SETDRIFT_REDACTED","color":"teal"}}`) {
					t.Errorf("%d parts joined by %s in %s: kept", n, sep, in)
				}
			}
		}
	}
}

// check that a hash match alone never blanks a name, a namespace, a selector or a short label value, the floor still blanks one at the path as written
func TestFoundHashKeepsIdentity(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	m := `{"metadata":{"name":"postgres","namespace":"postgres","labels":{"app":"postgres"}},"spec":{"serviceName":"postgres","selector":{"matchLabels":{"app":"postgres"}},"template":{"metadata":{"labels":{"app":"postgres"}},"spec":{"containers":[{"name":"db","env":[{"name":"POSTGRES_PASSWORD","value":"postgres"}]}]}}}}`
	keys := []string{"f:spec", "f:template", "f:spec", "f:containers", "i:0", "f:env", "i:0", "f:value"}
	v, err := foundmatrix.Case{Keys: keys}.Report(m, key)
	if err != nil {
		t.Fatal(err)
	}
	s := foundmatrix.Snapshot(m)
	if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(m, `"value":"postgres"`, `"value":"SETDRIFT_REDACTED"`, 1)
	want = strings.Replace(want, `"serviceName":"postgres"`, `"serviceName":"SETDRIFT_REDACTED"`, 1)
	if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

// check that an empty mark whose steps reach nothing blanks nothing and names nothing, and one whose steps reach the value names it once
func TestFoundEmptyMarkRecordsHandled(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	empty, _ := redact.EmptyMark(key)
	v := agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: []string{"f:data", "f:PASSWORD"}, Path: "data.PASSWORD", Mark: empty}
	s := foundmatrix.Snapshot(`{"metadata":{"name":"web"}}`)
	if f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil || f.Fields != 0 || len(f.Fallbacks) != 0 {
		t.Errorf("steps that reach nothing: %+v %v", f, err)
	}
	s = foundmatrix.Snapshot(`{"data":{"PASSWORD":"fake-acme-pw1"}}`)
	if f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil || f.Fields != 1 || len(f.Fallbacks) != 1 || f.Fallbacks[0].Reason != redact.FallbackMarkEmpty || f.Fallbacks[0].Path != "data.PASSWORD" {
		t.Errorf("steps that reach the value: %+v %v", f, err)
	}
}

// check that only a map is a label map, a string or a list under a selector or labels key is blanked when the object is
func TestFoundLabelMapsOnlyMaps(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	val := "fake-acme-" + "pw1secret"
	tc := foundmatrix.Case{Keys: []string{"f:metadata", "f:annotations", "f:token"}}
	v, err := tc.Report(`{"metadata":{"name":"web","annotations":{"token":"`+val+`"}}}`, foundKey(t))
	if err != nil {
		t.Fatal(err)
	}
	s := foundmatrix.Snapshot(`{"metadata":{"name":"web","labels":{"app":"web"}},"spec":{"selector":"token=` + val + `","labels":["` + val + `"],"template":{"metadata":{"labels":{"app":"web"}}}}}`)
	if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, nil); err != nil {
		t.Fatal(err)
	}
	want := `{"metadata":{"name":"web","labels":{"app":"web"}},"spec":{"selector":"SETDRIFT_REDACTED","labels":["SETDRIFT_REDACTED"],"template":{"metadata":{"labels":{"app":"web"}}}}}`
	if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

// check that a whole object blanked for a mark that cant be used keeps what names it and its label maps, blanks the rest, an annotation and a container the value moved to among them, and names its path
func TestFoundUnusableKeepsIdentity(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	val := "fake-acme-" + "pw1secret"
	reported := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","uid":"u-1","resourceVersion":"7","labels":{"app":"web"},"annotations":{"team":"shop"}},"data":{"PASSWORD":"` + val + `","color":"teal"}}`
	captured := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","uid":"u-1","resourceVersion":"8","labels":{"app":"web"},"annotations":{"team":"shop","note":"` + val + `"}},"binaryData":{"logo":"eA=="}}`
	v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(reported, key)
	if err != nil {
		t.Fatal(err)
	}
	s := &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: captured}}}
	f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop","uid":"u-1","resourceVersion":"8","labels":{"app":"web"},"annotations":{"team":"SETDRIFT_REDACTED","note":"SETDRIFT_REDACTED"}},"binaryData":{"logo":"U0VURFJJRlRfUkVEQUNURUQ="}}`
	if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
	if len(f.Fallbacks) != 1 || f.Fallbacks[0].Path != redact.WholeObjectPath || f.Fallbacks[0].Reason != redact.FallbackMarkUnverifiable || f.Fallbacks[0].Fields != 3 {
		t.Errorf("fallbacks %+v", f.Fallbacks)
	}
}

// check that a value its mark cant find is still blanked where its steps, or a stand-in's renumbering, put it in a label map, the map the object's fallback keeps
func TestFoundUnusableLabels(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	val := "fake-acme-" + "pw1secret"
	id1, id5 := "1a2b3c4d"+"5e6f7081", "5a2b3c4d"+"5e6f7085"
	reported := `{"metadata":{"name":"web","labels":{"app":"web","` + id5 + `":"` + val + `"}},"spec":{"selector":{"matchLabels":{"app":"web"}}}}`
	tc := foundmatrix.Case{Keys: []string{"f:metadata", "f:labels", "f:" + id5}}
	v, err := tc.Report(reported, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, captured := range []string{reported,
		`{"metadata":{"name":"web","labels":{"app":"web","` + id1 + `":"teal","` + id5 + `":"` + val + `"}},"spec":{"selector":{"matchLabels":{"app":"web"}}}}`} {
		s := foundmatrix.Snapshot(captured)
		f, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := s.GetResources()[0].GetManifestJson()
		if strings.Contains(got, val) || !strings.Contains(got, `"app":"web"`) || len(f.Fallbacks) != 1 {
			t.Errorf("%s: %+v", got, f.Fallbacks)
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
	cryptotest.SetGlobalRandom(t, 1)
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
	cryptotest.SetGlobalRandom(t, 1)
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
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	idKey := "1a2b3c4d" + "5e6f7081"
	cases := []struct {
		name, reported, captured string
		keys                     []string
		// want is the manifest blanked, reason and path the one fallback, empty for none
		want, reason, path string
	}{
		// a value the mark finds nowhere is followed by its steps as written, as with no mark and as main did, so a mark is never less safe than none
		{"the flag and its value removed", `{"args":["--password","pw1","--color","teal","--port","8080"]}`, `{"args":["--color","teal","--port","8080"]}`,
			[]string{"f:args", "i:1"}, `{"args":["--color","SETDRIFT_REDACTED","--port","8080"]}`, "", ""},
		{"a stand-in key removed beside a number", `{"spec":{"` + idKey + `":"pw1","replicas":3,"color":"teal"}}`, `{"spec":{"replicas":3,"color":"teal"}}`,
			[]string{"f:spec", "f:" + idKey}, `{"spec":{"replicas":3,"color":"SETDRIFT_REDACTED"}}`, redact.FallbackMarkNotFound, "spec"},
		{"an env item renamed and rotated", `{"env":[{"name":"DB_PASS","value":"pw1"},{"name":"LOG","value":"info"}]}`, `{"env":[{"name":"LOG","value":"info"},{"name":"DATABASE_PASS","value":"pw2"}]}`,
			[]string{"f:env", "i:0", "f:value"}, `{"env":[{"name":"LOG","value":"SETDRIFT_REDACTED"},{"name":"DATABASE_PASS","value":"pw2"}]}`, "", ""},
		{"an env item renamed, the value kept", `{"env":[{"name":"DB_PASS","value":"pw1"},{"name":"LOG","value":"info"}]}`, `{"env":[{"name":"LOG","value":"info"},{"name":"DATABASE_PASS","value":"pw1"}]}`,
			[]string{"f:env", "i:0", "f:value"}, `{"env":[{"name":"LOG","value":"SETDRIFT_REDACTED"},{"name":"DATABASE_PASS","value":"SETDRIFT_REDACTED"}]}`, "", ""},
		{"an unnamed item inserted, numbers and bools beside it", `{"items":[{"value":"pw1","weight":5,"on":true}]}`, `{"items":[{"value":"teal","weight":7,"on":false},{"value":"pw1","weight":5,"on":true}]}`,
			[]string{"f:items", "i:0", "f:value"}, `{"items":[{"on":false,"value":"SETDRIFT_REDACTED","weight":7},{"on":true,"value":"SETDRIFT_REDACTED","weight":5}]}`, "", ""},
		{"a sidecar injected before it", `{"containers":[{"name":"web","args":["--password","pw1"]}]}`, `{"containers":[{"name":"istio-proxy","args":["proxy","--password","x"]},{"name":"web","args":["-v","--password","pw1"]}]}`,
			[]string{"f:containers", "i:0", "f:args", "i:1"}, `{"containers":[{"args":["proxy","SETDRIFT_REDACTED","x"],"name":"istio-proxy"},{"args":["-v","--password","SETDRIFT_REDACTED"],"name":"web"}]}`, "", ""},
		{"a template label's stand-in removed", `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","` + idKey + `":"pw1"}}}}}`,
			`{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"}}}}}`,
			[]string{"f:spec", "f:template", "f:metadata", "f:labels", "f:" + idKey}, `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web"}}}}}`, redact.FallbackLabelsKept, "spec.template.metadata.labels"},
		{"a template label's value moved to another label", `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","` + idKey + `":"fake-acme-pw1"}}}}}`,
			`{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","copy":"fake-acme-pw1"}}}}}`,
			[]string{"f:spec", "f:template", "f:metadata", "f:labels", "f:" + idKey}, `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","copy":"SETDRIFT_REDACTED"}}}}}`,
			redact.FallbackLabelsKept, "spec.template.metadata.labels"},
		// a label value found by its hash alone is kept when it's under minToken long, blanking a short common value like true breaks what worked
		{"a short template label's value moved to another label", `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","` + idKey + `":"pw1"}}}}}`,
			`{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","copy":"pw1"}}}}}`,
			[]string{"f:spec", "f:template", "f:metadata", "f:labels", "f:" + idKey}, `{"spec":{"selector":{"matchLabels":{"app":"web"}},"template":{"metadata":{"labels":{"app":"web","copy":"pw1"}}}}}`,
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

// check that a value is marked from the copy it was reported from, and blanks a later copy that drifted where marking the later copy would leave it, the steps as written blanked too
func TestFoundMarkedFromSource(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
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
		if got := s.GetResources()[0].GetManifestJson(); strings.Contains(got, val) {
			t.Errorf("marked from the source: %s", got)
		}
	}
}

// check that steps that cant drift blank just the field, and a field gone with its value blanks nothing
func TestFoundPlainSteps(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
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
	cryptotest.SetGlobalRandom(t, 1)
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
