// tests that blanking found values hashes each string of an object once, however many values are about it

package redact

import (
	"crypto/hmac"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that with many marked values about one object, each of its strings is hashed once a pass, not once a value
func TestFoundHashesOnce(t *testing.T) {
	key := []byte("acme-shop-fake-mark-key-32-bytes")
	const strs, rules = 200, 20
	var data []string
	for i := range strs {
		data = append(data, fmt.Sprintf(`"k%03d":"acme-value-%03d"`, i, i))
	}
	m := `{"data":{` + strings.Join(data, ",") + `}}`
	var values []agentprotocol.ReportedValue
	for i := range rules {
		keys := []string{"f:data", fmt.Sprintf("f:k%03d", i)}
		mark, ok := MarkReported(m, keys, key)
		if !ok {
			t.Fatal("not marked")
		}
		values = append(values, agentprotocol.ReportedValue{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: keys, Mark: mark})
	}
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: m}
	mk := newMarker(key)
	f, err := blankObject(r, values, mk)
	if err != nil || f.Fields != rules {
		t.Fatalf("blanked %d: %v", f.Fields, err)
	}
	// every string once, and the value each rule reaches checked once a round, two rounds
	if limit := strs + 2*rules; mk.values > limit {
		t.Errorf("%d value hashes for %d strings and %d values, at most %d", mk.values, strs, rules, limit)
	}
}

// check that a key of 16 bytes marks nothing and checks no mark, even one made and checked under that same key, so a short key never finds a value by a mark
func TestFoundShortKeySameOnBothSides(t *testing.T) {
	key := []byte("acme-shop-16-byt")
	if len(key) != 16 {
		t.Fatal("not 16 bytes")
	}
	val := "fake-acme-" + "pw1secret"
	reported := `{"data":{"PASSWORD":"` + val + `","color":"teal"}}`
	captured := `{"data":{"DB_PASS":"` + val + `","color":"teal"}}`
	keys := []string{"f:data", "f:PASSWORD"}
	if _, ok := MarkReported(reported, keys, key); ok {
		t.Error("a 16-byte key marked a value")
	}
	if _, ok := EmptyMark(key); ok {
		t.Error("a 16-byte key made an empty mark")
	}
	if MarkChecks(strings.Repeat("0", 64), key) {
		t.Error("a 16-byte key checked a mark")
	}
	// a mark made by hand under the same 16-byte key the blanking gets
	m := &marker{h: hmac.New(sha256.New, key)}
	mark := &agentprotocol.ReportedMark{Sum: m.sum(markValueDomain, val), Check: m.sum(markCheckDomain, "")}
	if MarkChecks(mark.Check, key) {
		t.Error("a 16-byte key checked its own mark")
	}
	r := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: captured}
	f, err := BlankObjectFound(r, []agentprotocol.ReportedValue{{Kind: "ConfigMap", Namespace: "shop", Name: "web", Keys: keys, Mark: mark}}, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Fallbacks) != 1 || f.Fallbacks[0].Reason != FallbackMarkUnverifiable || f.Fallbacks[0].Path != WholeObjectPath || strings.Contains(r.GetManifestJson(), val) {
		t.Errorf("a 16-byte mark was used: %+v %s", f.Fallbacks, r.GetManifestJson())
	}
}

// check that a value blanked already is marked by its anchors alone, the way the platform marks it again from a copy it blanked after the key changed, and with no anchor isnt marked
func TestMarkBlankedByAnchors(t *testing.T) {
	key := []byte("acme-shop-fake-mark-key-32-bytes")
	args := `{"args":["--password","` + Placeholder + `","--color","teal"]}`
	mark, ok := MarkReported(args, []string{"f:args", "i:1"}, key)
	if !ok || mark.Sum != "" || len(mark.Anchors) != 2 || mark.Anchors[1] == "" || !MarkChecks(mark.Check, key) {
		t.Fatalf("blanked arg: %+v %v", mark, ok)
	}
	if checkMark(mark, []string{"f:args", "i:1"}, newMarker(key)) != "" {
		t.Error("an anchors-only mark cant be used")
	}
	if _, ok := MarkReported(`{"data":{"PASSWORD":"`+Placeholder+`"}}`, []string{"f:data", "f:PASSWORD"}, key); ok {
		t.Error("a blanked value with no anchor was marked")
	}
	if MarkChecks(mark.Check, []byte("acme-shop-other-mark-key-32-byte")) {
		t.Error("another key checked the mark")
	}
}

// longSigned gives back an n-byte value like a long base64 key, no two parts alike, a / every 7 bytes and a sign of = : @ + every 21, so one word holds n/7 parts
func longSigned(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "%06x", i)
		if i%3 == 2 {
			b.WriteByte("=:@+"[i/3%4])
		} else {
			b.WriteByte('/')
		}
	}
	return b.String()[:n]
}

// tokenBytes is how many bytes tokens gives back for s, what hashing them costs
func tokenBytes(s string) int {
	n := 0
	for _, t := range tokens(s) {
		n += len(t)
	}
	return n
}

// check that the bytes tokens gives grow linearly with one long word, the edge spans add a bounded number of spans per run, never one per pair of parts
func TestTokensLinear(t *testing.T) {
	for _, shape := range []string{"V", "--key=V", "export KEY=\"V\"", "https://admin:V@db/shop"} {
		small := tokenBytes(strings.ReplaceAll(shape, "V", longSigned(64<<10)))
		large := tokenBytes(strings.ReplaceAll(shape, "V", longSigned(1<<20)))
		// 16 times the input, so linear gives 16 times the bytes, quadratic 256 times
		if ratio := float64(large) / float64(small); ratio > 20 {
			t.Errorf("%s: 1 MB gives %d token bytes, 64 KB %d, %.1f times, want about 16", shape, large, small, ratio)
		}
		// edgeParts squared spans per run per split, each with its trimmed and = run forms, plus the spans of up to maxSpan parts
		if per := float64(large) / float64(1<<20); per > 4*3*edgeParts*edgeParts+60 {
			t.Errorf("%s: %.0f token bytes per byte of input", shape, per)
		}
	}
}

// the cost of the tokens of a 1 MB value with a sign every 7 bytes
func BenchmarkTokensLong(b *testing.B) {
	s := "export KEY=\"" + longSigned(1<<20) + "\""
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		tokens(s)
	}
}

// the cost of hashing every string of an object holding a 1 MB value with a sign every 7 bytes
func BenchmarkSumsLong(b *testing.B) {
	key := []byte("acme-shop-fake-mark-key-32-bytes")
	m := newMarker(key)
	root := map[string]any{"data": map[string]any{"ARGS": "export KEY=\"" + longSigned(1<<20) + "\"", "color": "teal"}}
	// one hash to look for, so the run scan runs as it does with a marked value
	want := map[[sha256.Size]byte]bool{{1}: true}
	b.SetBytes(1 << 20)
	for b.Loop() {
		newSums(root, m, want)
	}
}

// compactJSON gives back about n bytes of compact JSON, keys and values like a ConfigMap's, so one run of the narrow split holds all of it
func compactJSON(n int) string {
	var b strings.Builder
	b.WriteString(`{"items":[`)
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, `{"name":"acme-%06x","url":"https://db.acme.internal:5432/shop/%d","tags":["a","b"]},`, i, i)
	}
	return strings.TrimSuffix(b.String(), ",") + "]}"
}

// check that the bytes the run scan hashes and the spans it ends grow linearly with a long word and with compact JSON, never with its parts squared
func TestScanLinear(t *testing.T) {
	want := map[[sha256.Size]byte]bool{{1}: true}
	cost := func(s string) (int, int) {
		m := newMarker([]byte("acme-shop-fake-mark-key-32-bytes"))
		m.scan(s, want)
		return m.scanBytes, m.scanEnds
	}
	shapes := map[string]func(int) string{
		"long word":    longSigned,
		"line":         func(n int) string { return "export KEY=\"" + longSigned(n) + "\" && run" },
		"compact JSON": compactJSON,
	}
	for name, shape := range shapes {
		smallBytes, smallEnds := cost(shape(16 << 10))
		largeBytes, largeEnds := cost(shape(256 << 10))
		// 16 times the input, so linear gives 16 times, quadratic 256 times
		if r := float64(largeBytes) / float64(smallBytes); r > 20 {
			t.Errorf("%s: 256 KB hashes %d bytes, 16 KB %d, %.1f times, want about 16", name, largeBytes, smallBytes, r)
		}
		if r := float64(largeEnds) / float64(smallEnds); r > 20 {
			t.Errorf("%s: 256 KB ends %d spans, 16 KB %d, %.1f times, want about 16", name, largeEnds, smallEnds, r)
		}
		// each byte is hashed once by each start of the midParts parts before it and its trimmed starts, two splits
		if per := float64(largeBytes) / float64(256<<10); per > 2*(maxTrim+1)*midParts {
			t.Errorf("%s: %.0f bytes hashed per byte of input", name, per)
		}
		t.Logf("%s: %.1f bytes hashed and %.2f spans ended per byte of 256 KB", name, float64(largeBytes)/float64(256<<10), float64(largeEnds)/float64(256<<10))
	}
}

// the cost of the run scan over 1 MB of compact JSON
func BenchmarkScanCompactJSON(b *testing.B) {
	m := newMarker([]byte("acme-shop-fake-mark-key-32-bytes"))
	want := map[[sha256.Size]byte]bool{{1}: true}
	s := compactJSON(1 << 20)
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		m.scan(s, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
