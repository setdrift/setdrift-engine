// checks that a reported value is blanked wherever it sits in a run of parts, however many parts it holds, with fake values only

package redact_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"testing/cryptotest"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/redact/foundmatrix"
)

// fakeParts gives back n parts made from a fixed seed, the same on every run, none alike
func fakeParts(seed string, n int) []string {
	parts := make([]string, n)
	for i := range parts {
		sum := sha256.Sum256([]byte(seed + "-" + strconv.Itoa(i)))
		parts[i] = "acme" + hex.EncodeToString(sum[:4])
	}
	return parts
}

// keptAt reports a PASSWORD value, puts run in an ARGS string with the value at V, and gives back whether the value is left after BlankFound
func keptAt(t *testing.T, key []byte, val, run string) bool {
	t.Helper()
	return keptIn(t, key, val, strings.Replace(run, "V", val, 1))
}

// keptIn is keptAt with the ARGS string given whole
func keptIn(t *testing.T, key []byte, val, args string) bool {
	t.Helper()
	m, _ := json.Marshal(map[string]any{"data": map[string]any{"PASSWORD": val, "color": "teal"}})
	v, err := foundmatrix.Case{Keys: []string{"f:data", "f:PASSWORD"}}.Report(string(m), key)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"data": map[string]any{"ARGS": args, "color": "teal"}})
	s := foundmatrix.Snapshot(string(b))
	if _, err := redact.BlankFound(s, []agentprotocol.ReportedValue{v}, key); err != nil {
		t.Fatal(err)
	}
	// the value is looked for in the string as it reads, not its JSON text, where a double quote in it is escaped
	var got struct{ Data map[string]string }
	if err := json.Unmarshal([]byte(s.GetResources()[0].GetManifestJson()), &got); err != nil {
		t.Fatal(err)
	}
	return strings.Contains(got.Data["ARGS"], val)
}

// check that a value of 2 to 40 parts is blanked at the start, the middle and the end of a run with 5 parts beside it, for each narrow sign
func TestFoundAtEveryPosition(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	kept, total := 0, 0
	for _, n := range []int{2, 6, 7, 8, 13, 40} {
		for _, sep := range []string{"/", ":", "=", "@"} {
			val := strings.Join(fakeParts(fmt.Sprintf("v%d%s", n, sep), n), sep)
			side := strings.Join(fakeParts("side"+sep, 5), sep)
			for pos, run := range map[string]string{"start": "V" + sep + side, "middle": side + sep + "V" + sep + side, "end": side + sep + "V"} {
				total++
				if keptAt(t, key, val, run) {
					kept++
					t.Errorf("%d parts joined by %s at the %s of a run: kept", n, sep, pos)
				}
			}
		}
	}
	t.Logf("%d of %d kept", kept, total)
}

// check the real shapes the bar names, a URL whose path runs past a long password and a 256-byte base64 value inside a path
func TestFoundRealShapes(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	pw := strings.Join(fakeParts("url", 8), "/")
	b64 := longBase64(256)
	for name, c := range map[string]struct{ val, run string }{
		"a password in a URL with a long path": {pw, "https://admin:V@db.acme.internal/shop/orders/v1/items/list"},
		"a 256-byte base64 value mid-path":     {b64, "s3://acme-shop/orders/v1/V/items/list/today/now"},
		"a 256-byte base64 value after a flag": {b64, "--key=V"},
	} {
		if keptAt(t, key, c.val, c.run) {
			t.Errorf("%s: kept", name)
		}
	}
}

// edgeQuoteForms are the forms a value takes at its edges, plain, a double quote at its start, its end or both, and double quotes inside it between its parts
var edgeQuoteForms = []struct {
	name string
	make func(parts []string, sep string) string
}{
	{"plain", func(p []string, sep string) string { return strings.Join(p, sep) }},
	{"quote first", func(p []string, sep string) string { return `"` + strings.Join(p, sep) }},
	{"quote last", func(p []string, sep string) string { return strings.Join(p, sep) + `"` }},
	{"quoted", func(p []string, sep string) string { return `"` + strings.Join(p, sep) + `"` }},
	{"quotes inside", func(p []string, sep string) string { return strings.Join(p, `"`+sep+`"`) }},
}

// quoteWrappers are the strings a value sits in, a YAML or shell quote around it, a flag, an env line, a URL, raw JSON text and an argument
var quoteWrappers = []func(v string) string{
	func(v string) string { return "password: '" + v + "'" },
	func(v string) string { return "export PW='" + v + "'" },
	func(v string) string { return "--password=" + v },
	func(v string) string { return "PW=" + v },
	func(v string) string { return "postgres://admin:" + v + "@db/shop" },
	func(v string) string { b, _ := json.Marshal(map[string]string{"password": v}); return string(b) },
	func(v string) string { return "--secret " + v },
}

// check the 840 probes of a value with double quotes at its edges or inside, in each wrapper, at each part count and narrow sign, 0 kept
func TestFoundEdgeQuoteProbes(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	key := foundKey(t)
	kept, total := 0, 0
	for _, n := range []int{2, 6, 7, 8, 13, 40} {
		for _, sep := range []string{"/", ":", "=", "@"} {
			parts := fakeParts(fmt.Sprintf("q%d%s", n, sep), n)
			for _, f := range edgeQuoteForms {
				val := f.make(parts, sep)
				for _, w := range quoteWrappers {
					total++
					if args := w(val); keptIn(t, key, val, args) {
						kept++
						t.Errorf("%d parts joined by %s, %s, in %s: kept", n, sep, f.name, w("V"))
					}
				}
			}
		}
	}
	t.Logf("%d of %d kept", kept, total)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
