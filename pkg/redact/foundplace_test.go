// tests that a reported value is found and blanked wherever it sits in a run of parts, at its start, in its middle or at its end, however many parts it has

package redact_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/redact/foundmatrix"
)

// placeKey is a fixed fake mark key, so every run hashes the same
var placeKey = []byte("acme-shop-fake-" + "place-key-32-byte")

// fakeParts gives back n fresh fake parts from r, each 18 bytes
func fakeParts(r *rand.Rand, n int) []string {
	const letters = "abcdefghijklmnopqrstuvwxyz0123456789"
	out := make([]string, n)
	for i := range out {
		b := []byte("acme-fake-")
		for range 8 {
			b = append(b, letters[r.IntN(len(letters))])
		}
		out[i] = string(b)
	}
	return out
}

// keptIn reports val as data.PASSWORD, captures an object whose ARGS holds text, and tells if text was kept after blanking
func keptIn(t *testing.T, val, text string) bool {
	t.Helper()
	m, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "color": "teal"}})
	v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(string(m), placeKey)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"ARGS": text, "color": "teal"}})
	s := foundmatrix.Snapshot(string(b))
	if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, placeKey); err != nil {
		t.Fatal(err)
	}
	return !sameJSON(t, s.GetResources()[0].GetManifestJson(), `{"data":{"ARGS":"SETDRIFT_REDACTED","color":"teal"}}`)
}

// check that a value of 2 to 40 parts at the start, middle and end of a run with 6 parts on each side is blanked, for each narrow sign, 0 kept
func TestFoundAnyPlaceInRun(t *testing.T) {
	r := rand.New(rand.NewPCG(583, 10))
	kept, total := 0, 0
	for _, n := range []int{2, 6, 7, 8, 13, 40} {
		for _, sep := range []string{"/", ":", "=", "@"} {
			val := strings.Join(fakeParts(r, n), sep)
			before := strings.Join([]string{"acme", "shop", "orders", "v1", "items", "list"}, sep)
			after := strings.Join([]string{"db", "acme", "internal", "shop", "prod", "east"}, sep)
			for _, place := range []struct{ name, text string }{
				{"start", val + sep + after},
				{"middle", before + sep + val + sep + after},
				{"end", before + sep + val},
				{"middle of a line", "run " + before + sep + val + sep + after + " now"},
			} {
				total++
				if keptIn(t, val, place.text) {
					kept++
					t.Errorf("%d parts joined by %s at the %s: kept", n, sep, place.name)
				}
			}
		}
	}
	t.Logf("%d of %d kept", kept, total)
}

// check the real shapes by name, a password in a URL with a long path, a value among colon fields, and a one-line base64 key of 256 bytes inside a path and a URL
func TestFoundRealShapesInRun(t *testing.T) {
	r := rand.New(rand.NewPCG(583, 11))
	raw := make([]byte, 192)
	for i := range raw {
		raw[i] = byte(r.Uint32())
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	if len(b64) != 256 {
		t.Fatalf("base64 of %d bytes", len(b64))
	}
	cases := []struct{ name, val, text string }{
		{"base64 in a URL", b64, "https://admin:V@db.acme.internal/shop/orders/v1/items/list"},
		{"base64 in a path", b64, "acme/shop/orders/v1/items/V/list/east/prod/blue/green"},
		{"base64 after a flag in a line", b64, "run --token=V --color=teal"},
	}
	for _, n := range []int{7, 8, 13} {
		for _, sep := range []string{"/", ":", "=", "@"} {
			val := strings.Join(fakeParts(r, n), sep)
			cases = append(cases,
				struct{ name, val, text string }{fmt.Sprintf("%d parts by %s in a URL", n, sep), val, "https://admin:V@db.acme.internal/shop/orders/v1/items/list"},
				struct{ name, val, text string }{fmt.Sprintf("%d parts by %s among colon fields", n, sep), val, "a:b:c:d:e:f:V:g:h:i:j:k"},
				struct{ name, val, text string }{fmt.Sprintf("%d parts by %s before a query", n, sep), val, "https://db.acme.internal/shop/orders/v1/items/V?sslmode=require&app=shop"},
				struct{ name, val, text string }{fmt.Sprintf("%d parts by %s after a semicolon", n, sep), val, "app=shop;V/db/acme/internal/shop/prod/east"})
		}
	}
	for _, c := range cases {
		if keptIn(t, c.val, strings.ReplaceAll(c.text, "V", c.val)) {
			t.Errorf("%s: kept", c.name)
		}
	}
}

// check that a value that starts or ends with a double quote is found inside a quoted wrapper, the wrapper trimmed and not the value's own quote, at short and long part counts
func TestFoundEdgeQuoteInWrapper(t *testing.T) {
	r := rand.New(rand.NewPCG(583, 12))
	kept, total := 0, 0
	for _, n := range []int{1, 2, 6, 7, 13} {
		for _, edge := range []struct{ name, pre, post string }{{"leading", `"`, ""}, {"trailing", "", `"`}, {"both", `"`, `"`}} {
			val := edge.pre + strings.Join(fakeParts(r, n), ":") + edge.post
			for _, wrap := range []string{"password: 'V'", "export PW='V'", "export PW='V' && run", `--password=[V]`, "acme/shop/v1/items/list:(V):db/acme/internal/shop/east"} {
				total++
				if keptIn(t, val, strings.ReplaceAll(wrap, "V", val)) {
					kept++
					t.Errorf("%d parts, %s quote, in %s: kept", n, edge.name, wrap)
				}
			}
			// raw JSON text, the value's quote escaped
			total++
			esc, _ := json.Marshal(val)
			if keptIn(t, val, `{"password":`+string(esc)+`,"color":"teal"}`) {
				kept++
				t.Errorf("%d parts, %s quote, in raw JSON text: kept", n, edge.name)
			}
		}
	}
	t.Logf("%d of %d kept", kept, total)
}

// check that a value found whole at its steps is found again in every other string that holds it, however many parts it has and wherever it sits
func TestFoundCopyAnyLength(t *testing.T) {
	r := rand.New(rand.NewPCG(583, 13))
	for _, n := range []int{7, 40, 41, 100} {
		val := strings.Join(fakeParts(r, n), "/")
		m, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "color": "teal"}})
		v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(string(m), placeKey)
		if err != nil {
			t.Fatal(err)
		}
		line := "acme/shop/orders/v1/items/list/" + val + "/db/acme/internal/shop/prod/east"
		b, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "ARGS": line, "color": "teal"}})
		s := foundmatrix.Snapshot(string(b))
		if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, placeKey); err != nil {
			t.Fatal(err)
		}
		if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, `{"data":{"PASSWORD":"SETDRIFT_REDACTED","ARGS":"SETDRIFT_REDACTED","color":"teal"}}`) {
			t.Errorf("%d parts: the copy was kept", n)
		}
	}
}

// check that a value found whole isnt taken for part of a longer word, a string that holds it only inside a word is kept
func TestFoundCopyNotInsideWord(t *testing.T) {
	val := "acme-fake-" + "shopkeep" + "/orders/v1/items/list/east/prod"
	m, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "color": "teal"}})
	v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(string(m), placeKey)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "NOTE": "x" + val + "x", "color": "teal"}})
	s := foundmatrix.Snapshot(string(b))
	if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, placeKey); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": "SETDRIFT_REDACTED", "NOTE": "x" + val + "x", "color": "teal"}})
	if got := s.GetResources()[0].GetManifestJson(); !sameJSON(t, got, string(want)) {
		t.Errorf("a word holding the value was blanked: %s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
