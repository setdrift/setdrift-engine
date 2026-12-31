// tests that a compressed value the collector cant read in full is never kept as it is, raw deflate or zstd, in an annotation or a field, and that an object's values share one budget for what the gatekeeper inflates
// the gatekeeper stops a snapshot on each of these, so the collector replaces them first, and random bytes that only look compressed are kept

package redact_test

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"setdrift.io/setdrift-engine/internal/testguard"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// deflated gives back s as raw deflate in base64, with no header
func deflated(s string) string {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.BestCompression)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// zstded gives back s as zstd in base64, the frame naming its size, as encoders write it
func zstded(t *testing.T, s string) string {
	t.Helper()
	w, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	return base64.StdEncoding.EncodeToString(w.EncodeAll([]byte(s), nil))
}

// cutHalf gives back base64 of the first half of the bytes b64 is of
func cutHalf(b64 string) string {
	raw, _ := base64.StdEncoding.DecodeString(b64)
	return base64.StdEncoding.EncodeToString(raw[:len(raw)/2])
}

// randomUpper gives back n characters of an AWS access key's alphabet, random and made at run time
func randomUpper(r *rand.Rand, n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// settingsText gives back about n bytes of a settings file with nothing secret in it, its owners random and made at run time
func settingsText(r *rand.Rand, n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %d of the shop's settings, region us-east-1, owner team-%d\n", i, r.IntN(1000))
	}
	return b.String()
}

// configMapWith gives back a ConfigMap web in shop with data and annotations, through the redactor
func configMapWith(t *testing.T, data, ann map[string]any) *resource.Object {
	t.Helper()
	meta := map[string]any{"name": "web", "namespace": "shop"}
	if ann != nil {
		meta["annotations"] = ann
	}
	return process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data}))
}

// check that raw deflate cut short is judged by what came out before the cut, in an annotation and in data, settings kept and a credential replaced, and that whole raw deflate holding a Secret's copy is dropped
func TestCutDeflateRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 11))
	cut := cutHalf(deflated(settingsText(r, 64<<10)))
	// in data base64 of bytes that arent text reads as a random value, so the settings are kept in an annotation
	o := configMapWith(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": cut})
	if !strings.Contains(manifestJSON(t, o.Object), cut) || len(o.Redactions) > 0 {
		t.Errorf("the cut stream of settings wasnt kept: %v %v", paths(o), o.Findings)
	}
	key := cutHalf(deflated("aws_access_key_id = AKIA" + randomUpper(r, 16) + "\n" + settingsText(r, 64<<10)))
	o = configMapWith(t, map[string]any{"settings": key, "mode": "debug"}, map[string]any{"shop.example.com/state": key})
	if strings.Contains(manifestJSON(t, o.Object), key) {
		t.Error("the cut stream with a credential was kept")
	}
	if o.Object["data"].(map[string]any)["mode"] != "debug" {
		t.Error("a plain value beside it was changed")
	}
	secret := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"mode":"` + randomOf(r, 24) + `"}}`
	o = configMapWith(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": deflated(secret)})
	if _, ok := o.GetAnnotations()["shop.example.com/state"]; ok {
		t.Error("the Secret's copy in raw deflate was kept")
	}
}

// check that zstd past what the object may inflate is replaced, in an annotation and in data, it read as not compressed before
func TestZstdPastBudgetReplaced(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 13))
	big := zstded(t, settingsText(r, 5<<20))
	o := configMapWith(t, map[string]any{"settings": big, "mode": "debug"}, map[string]any{"shop.example.com/state": big})
	if strings.Contains(manifestJSON(t, o.Object), big) {
		t.Error("zstd past the budget was kept")
	}
	// zstd that fits is kept, in binaryData, in data its base64 reads as a random value
	small := zstded(t, settingsText(r, 64<<10))
	o = process(t, manifestJSON(t, map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "web", "namespace": "shop"}, "binaryData": map[string]any{"settings.zst": small}}))
	if len(o.Redactions) > 0 {
		t.Errorf("zstd that fits was redacted: %v", paths(o))
	}
}

// check that an object's values share one budget for what the gatekeeper inflates, half the gatekeeper's, so a ConfigMap of twelve gzipped values of 900 KiB keeps about four and replaces the rest
// each had a budget of its own before, so the collector kept all twelve and the gatekeeper, which counts them together, locked down
// the values replaced get a finding saying they couldnt be checked, not that they looked like a secret
func TestFieldsShareInflateBudget(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 17))
	data := map[string]any{}
	for i := range 12 {
		data[fmt.Sprintf("log-%02d.gz", i)] = gzipBase64(settingsText(r, 900<<10))
	}
	o := configMapWith(t, data, nil)
	kept := 0
	for _, v := range o.Object["data"].(map[string]any) {
		if v != redact.Placeholder {
			kept++
		}
	}
	if kept == 0 || kept*900<<10 > 4<<20 {
		t.Errorf("kept %d of 12, want some, at most 4 MiB inflated", kept)
	}
	if len(o.Findings) != 1 || o.Findings[0].Code != "VALUE_NOT_CHECKED" || strings.Contains(o.Findings[0].Message, "looks like a secret") {
		t.Errorf("findings: %v", o.Findings)
	}
}

// check that a gzipped value too large to inflate in full gets a finding saying it was too large to check, not that it looked like a secret
func TestGzipTooLargeFinding(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 19))
	o := configMapWith(t, map[string]any{"settings": gzipBase64(settingsText(r, 1<<20+1024))}, nil)
	if len(o.Findings) != 1 {
		t.Fatalf("findings: %v", o.Findings)
	}
	f := o.Findings[0]
	if f.Code != "VALUE_NOT_CHECKED" || !strings.Contains(f.Message, "too large to check") || strings.Contains(f.Message, "looks like a secret") {
		t.Errorf("finding: %s %s", f.Code, f.Message)
	}
}

// check that random runs the length of a trust bundle's lines never read as a stream cut short or too large, 300,000 of them and as many again starting with a zlib header
// the runs are the same every time, the magic numbers themselves are TestMagicHeaders'
func TestRandomRunsKept(t *testing.T) {
	testguard.Heavy(t)
	r := rand.New(rand.NewPCG(1798667831579025191, 23))
	raw := make([]byte, 48)
	hits := 0
	for i := range 600_000 {
		for j := range raw {
			raw[j] = byte(r.Uint32())
		}
		if i >= 300_000 {
			raw[0], raw[1] = 0x78, 0x01
		}
		if redact.Stops(raw) {
			hits++
		}
	}
	if hits > 0 {
		t.Fatalf("%d of 600,000 random runs were refused", hits)
	}
}

// check that the bytes under runs of one letter or a few, like a group's padded name, never read as a stream cut short, they can read as raw deflate that runs on to their end
func TestRepeatedRunsKept(t *testing.T) {
	for _, unit := range []string{"X", "x", "y", "z", "a", "ab", "abc", "Kind", "0", "AAAB", "XyZ1"} {
		for n := 40; n <= 130; n++ {
			run := strings.Repeat(unit, n/len(unit)+1)
			raw, err := base64.RawStdEncoding.DecodeString(run[:len(run)/4*4])
			if err != nil {
				t.Fatal(err)
			}
			if redact.Stops(raw) {
				t.Errorf("%d of %q was refused", n, unit)
			}
		}
	}
}

// randomOf gives back n letters and digits, random and made at run time
func randomOf(r *rand.Rand, n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// check that a ConfigMap of hex and base32 words that each gzip a MiB of text is judged fast, with what one object may gunzip, the words past it replaced as not checked
// each word was gunzipped on its own before, up to 1 MiB, so a ConfigMap of 0.9 MiB took over 30 seconds
func TestGzippedWordsBounded(t *testing.T) {
	bomb := func() []byte {
		var b bytes.Buffer
		w := gzip.NewWriter(&b)
		_, _ = w.Write([]byte(strings.Repeat("region: us-east-1\n", (1<<20)/18)))
		_ = w.Close()
		return b.Bytes()
	}()
	for name, word := range map[string]string{"hex": hex.EncodeToString(bomb), "base32": base32.StdEncoding.EncodeToString(bomb)} {
		var v strings.Builder
		for v.Len() < 900<<10 {
			v.WriteString(word + " ")
		}
		var o *resource.Object
		var took time.Duration
		// the bound is on CPU time, invoking testguard.Spent, which a busy machine doesnt add to
		testguard.Run(t, 512<<20, 10*time.Second, func() {
			took, _ = testguard.Spent(func() { o = configMapWith(t, map[string]any{"words": v.String()}, nil) })
		})
		if took > testguard.Within(10*time.Second) {
			t.Errorf("%s: used %s of CPU", name, took)
		}
		found := false
		for _, f := range o.Findings {
			found = found || f.Code == "VALUE_NOT_CHECKED"
		}
		if !found || strings.Contains(manifestJSON(t, o.Object), v.String()) {
			t.Errorf("%s: the words past the budget werent replaced as not checked", name)
		}
	}
}

// check that what the judging gunzips for one object is bounded by itself, not only by what the gatekeeper inflates
// base64url of gzip holds a _ in its header, so the gatekeeper, which reads standard base64 only, never inflates it, but the judging gunzips each word, so words of 900 KiB each past 4 MiB are replaced as not checked
func TestJudgedGzipBounded(t *testing.T) {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(strings.Repeat("region: us-east-1\n", (900<<10)/18)))
	_ = w.Close()
	word := base64.RawURLEncoding.EncodeToString(b.Bytes())
	if !strings.Contains(word[:16], "_") {
		t.Fatalf("the word doesnt hold a _ in its first 16 characters: %s", word[:16])
	}
	words := strings.TrimSpace(strings.Repeat(word+" ", 6))
	o := configMapWith(t, map[string]any{"words": words}, nil)
	found := false
	for _, f := range o.Findings {
		found = found || f.Code == "VALUE_NOT_CHECKED"
	}
	kept := strings.Count(manifestJSON(t, o.Object), word)
	if !found || kept == 0 || kept > 4 {
		t.Errorf("want 1 to 4 of the 6 words kept and the rest replaced as not checked, kept %d, not checked %v", kept, found)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
