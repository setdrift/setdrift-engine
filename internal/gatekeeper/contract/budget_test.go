// tests that one manifest cant make the check inflate without end, and that a check that runs too long or would inflate too much stops the snapshot

package contract

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gzipped gives back s gzipped then in base64
func gzipped(s string) string {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// configMap gives back a ConfigMap web in shop with data and annotations
func configMap(t *testing.T, data, ann map[string]any) *snapshotv1alpha1.Resource {
	t.Helper()
	meta := map[string]any{"name": "web", "namespace": "shop"}
	if ann != nil {
		meta["annotations"] = ann
	}
	b, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxManifest {
		t.Fatalf("the manifest is %d bytes", len(b))
	}
	return &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web", ManifestJson: string(b)}
}

// check that a manifest of many small strings that each inflate to 4 MiB stops at its budget, fast, as inflate-limit, in its data and in an annotation
// each string had its own budget before, so 190 of them took three and a half minutes
func TestManifestInflateBounded(t *testing.T) {
	v := gzipped(strings.Repeat("a", 4<<20))
	data := map[string]any{}
	for i := range 190 {
		data[fmt.Sprintf("k%03d", i)] = v
	}
	start := time.Now()
	got := newChecker().checkObject(configMap(t, data, nil))
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("took %s", took)
	}
	if got == nil || got.Rule != ruleInflate {
		t.Fatalf("got %v, want %s", got, ruleInflate)
	}
	// the same in annotations, which secretCopy reads too
	ann := map[string]any{}
	for i := range 40 {
		ann[fmt.Sprintf("shop.example.com/k%02d", i)] = gzipped(gzipped(strings.Repeat("region: us-east-1\n", 4<<20/18)))
	}
	start = time.Now()
	got = newChecker().checkObject(configMap(t, map[string]any{"mode": "debug"}, ann))
	if took := time.Since(start); took > 15*time.Second {
		t.Errorf("took %s", took)
	}
	if got == nil || got.Rule != ruleInflate {
		t.Fatalf("got %v, want %s", got, ruleInflate)
	}
}

// check that a gzipped value that inflates to less than the budget passes, a large file kept compressed in a ConfigMap
func TestInflateUnderBudgetPasses(t *testing.T) {
	var text strings.Builder
	for i := 0; text.Len() < 3<<20; i++ {
		fmt.Fprintf(&text, "line %d of the shop's access log, GET /orders/%d 200\n", i, i*7)
	}
	if v := newChecker().checkObject(configMap(t, map[string]any{"log.gz": gzipped(text.String())}, nil)); v != nil {
		t.Fatalf("got %v", v)
	}
}

// check that the snapshot's strings outside its manifests share one budget, and each manifest gets its own
func TestInflateBudgetPerManifest(t *testing.T) {
	c := newChecker()
	v := gzipped(strings.Repeat("a", 5<<20))
	if got := c.checkObject(configMap(t, map[string]any{"a": v}, nil)); got != nil {
		t.Fatalf("first: %v", got)
	}
	if got := c.checkObject(configMap(t, map[string]any{"a": v}, nil)); got == nil || got.Rule != ruleInflate {
		t.Fatalf("second without a fresh budget: %v", got)
	}
	c.fresh()
	if got := c.checkObject(configMap(t, map[string]any{"a": v}, nil)); got != nil {
		t.Fatalf("third with a fresh budget: %v", got)
	}
}

// check that a compressed stream cut short stops the snapshot as inflate-incomplete, in data, in an annotation and under more base64, the gatekeeper meeting it directly as a broken collector would send it
// and that a cut zlib stream whose first part isnt text, random bytes that only look like a zlib header, doesnt
func TestCutStreamStops(t *testing.T) {
	full := gzipped(strings.Repeat("region: us-east-1\n", 4096))
	raw, _ := base64.StdEncoding.DecodeString(full)
	cut := base64.StdEncoding.EncodeToString(raw[:len(raw)-12])
	for name, r := range map[string]*snapshotv1alpha1.Resource{
		"in data":           configMap(t, map[string]any{"settings": cut}, nil),
		"in an annotation":  configMap(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": cut}),
		"under more base64": configMap(t, map[string]any{"settings": base64.StdEncoding.EncodeToString([]byte(cut))}, nil),
	} {
		if got := newChecker().checkObject(r); got == nil || got.Rule != ruleIncomplete {
			t.Errorf("%s: got %v, want %s", name, got, ruleIncomplete)
		}
	}
	// the whole stream passes
	if got := newChecker().checkObject(configMap(t, map[string]any{"settings": full}, nil)); got != nil {
		t.Errorf("the whole stream: %v", got)
	}
	// zlib's header then bytes that inflate to something other than text, cut short
	var zb bytes.Buffer
	w, _ := zlib.NewWriterLevel(&zb, zlib.NoCompression)
	_, _ = w.Write(bytes.Repeat([]byte{0x00, 0x01, 0x02, 0xff}, 64))
	_ = w.Close()
	z := base64.StdEncoding.EncodeToString(zb.Bytes()[:zb.Len()-8])
	if got := newChecker().checkObject(configMap(t, map[string]any{"blob": z}, nil)); got != nil {
		t.Errorf("a cut zlib stream of bytes that arent text: %v", got)
	}
}

// check that a check that runs past its deadline stops the snapshot as check-too-slow
func TestCheckDeadline(t *testing.T) {
	defer func(d time.Duration) { checkTime = d }(checkTime)
	checkTime = time.Nanosecond
	s := clean(func(s *snapshotv1alpha1.Snapshot) {
		data := map[string]any{}
		for i := range 200 {
			data[fmt.Sprintf("k%03d", i)] = "teal"
		}
		s.Resources[0] = configMap(t, data, nil)
	})
	if _, v := Check(body(t, s), now); v == nil || v.Rule != ruleSlow {
		t.Fatalf("got %v, want %s", v, ruleSlow)
	}
}

// check that secretCopy reads each form of a Secret's copy the collector drops, and leaves copies of other kinds and YAML that only refers to a Secret
func TestSecretCopyForms(t *testing.T) {
	secret := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"mode":"debug"}}`
	yamlSecret := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\nstringData:\n  mode: debug\n"
	quoted, _ := json.Marshal(secret)
	twice, _ := json.Marshal(string(quoted))
	for name, v := range map[string]string{
		"JSON":                 secret,
		"no apiVersion":        `{"kind":"Secret","stringData":{"mode":"debug"}}`,
		"another apiVersion":   `{"apiVersion":"shop.example.com/v1","kind":"Secret","data":{}}`,
		"no kind, stringData":  `{"metadata":{"name":"db"},"stringData":{"mode":"debug"}}`,
		"no kind, data, type":  `{"type":"Opaque","data":{"mode":"ZGVidWc="}}`,
		"a list":               `[{"kind":"ConfigMap"},` + secret + `]`,
		"a list of encoded":    `["` + gzipped(secret) + `"]`,
		"a List":               `{"apiVersion":"v1","kind":"List","items":[` + secret + `]}`,
		"JSON text twice":      string(twice),
		"hex":                  fmt.Sprintf("%x", secret),
		"spaced base64":        strings.Join(strings.SplitAfter(gzipped(secret), "A"), " \t"),
		"YAML":                 yamlSecret,
		"YAML gzipped":         gzipped(yamlSecret),
		"YAML in JSON text":    `["` + strings.ReplaceAll(yamlSecret, "\n", `\n`) + `"]`,
		"YAML, second doc":     "kind: ConfigMap\n---\n" + yamlSecret,
		"YAML List":            "apiVersion: v1\nkind: List\nitems:\n- apiVersion: v1\n  kind: ConfigMap\n- apiVersion: v1\n  kind: Secret\n",
		"YAML List, indented":  "kind: List\nitems:\n  - metadata:\n      name: db\n    kind: Secret\n",
		"YAML list of objects": "- kind: ConfigMap\n- kind: Secret\n  stringData:\n    mode: debug\n",
		"named, with values":   `{"kind":"Secret","name":"db","stringData":{"mode":"debug"}}`,
		"YAML named, values":   "- kind: Secret\n  name: db\n  data:\n    mode: ZGVidWc=\n",
	} {
		if !newChecker().secretCopy(v, maxPeel) {
			t.Errorf("%s: not found", name)
		}
	}
	for name, v := range map[string]string{
		"a ConfigMap copy":          `{"apiVersion":"v1","kind":"ConfigMap","data":{"mode":"debug"}}`,
		"a secretRef in JSON":       `{"valuesFrom":[{"kind":"Secret","name":"values"}],"interval":"5m"}`,
		"a secretRef in YAML":       "valuesFrom:\n- kind: Secret\n  name: values\n",
		"a list of references":      `[{"kind":"Secret","name":"values"},{"kind":"ConfigMap","name":"settings"}]`,
		"a YAML list of references": "- kind: Secret\n  name: values\n- kind: ConfigMap\n  name: settings\n",
		"a nested ref in a List":    "kind: List\nitems:\n- kind: HelmRelease\n  spec:\n    valuesFrom:\n    - kind: Secret\n      name: values\n",
		"prose":                     "rotate the Secret before Friday",
		"a kind other than Secret":  "kind: SecretStore\nmetadata:\n  name: vault\n",
	} {
		if newChecker().secretCopy(v, maxPeel) {
			t.Errorf("%s: taken for a Secret's copy", name)
		}
	}
}

// deflated gives back s as raw deflate, with no header
func deflated(s string) []byte {
	var b bytes.Buffer
	w, _ := flate.NewWriter(&b, flate.BestCompression)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// zstded gives back s as zstd, the frame naming its size, as encoders write it
func zstded(t *testing.T, s string) []byte {
	t.Helper()
	w, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	return w.EncodeAll([]byte(s), nil)
}

// randomText gives back n letters and digits, random and made at run time
func randomText(r *rand.Rand, n int) string {
	return randomOf(r, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789", n)
}

// awsKey gives back an AWS access key ID's shape, random and made at run time
func awsKey(r *rand.Rand) string { return "AKIA" + randomOf(r, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", 16) }

// randomOf gives back n characters of alphabet, random and made at run time
func randomOf(r *rand.Rand, alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// check that raw deflate cut short stops the snapshot as inflate-incomplete, in data and in an annotation, like zlib, and that a whole raw deflate stream is read for what it holds
// a stream cut before minCut bytes of text came out, which random bytes can be, doesnt count
func TestRawDeflateRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 3))
	var text strings.Builder
	for i := 0; text.Len() < 64<<10; i++ {
		fmt.Fprintf(&text, "line %d of the shop's settings, region us-east-1, owner team-%s\n", i, randomText(r, 6))
	}
	full := deflated(text.String())
	cut := base64.StdEncoding.EncodeToString(full[:len(full)/2])
	for name, res := range map[string]*snapshotv1alpha1.Resource{
		"in data":          configMap(t, map[string]any{"settings": cut}, nil),
		"in an annotation": configMap(t, map[string]any{"mode": "debug"}, map[string]any{"shop.example.com/state": cut}),
	} {
		if got := newChecker().checkObject(res); got == nil || got.Rule != ruleIncomplete {
			t.Errorf("%s: got %v, want %s", name, got, ruleIncomplete)
		}
	}
	// the whole stream passes
	if got := newChecker().checkObject(configMap(t, map[string]any{"settings": base64.StdEncoding.EncodeToString(full)}, nil)); got != nil {
		t.Errorf("the whole stream: %v", got)
	}
	// a stream cut before minCut bytes came out passes, nothing readable came of it
	short := deflated("mode: debug, region: us-east-1, owner: team-web")
	if got := newChecker().checkObject(configMap(t, map[string]any{"settings": base64.StdEncoding.EncodeToString(append(short[:4:4], bytes.Repeat([]byte{0xff}, 30)...))}, nil)); got != nil {
		t.Errorf("a short cut stream: %v", got)
	}
	// a Secret's copy in raw deflate is found, and so is a credential, invoking secretCopy and detect, theyre defined in budget.go and detect.go
	secret := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"},"stringData":{"mode":"debug"}}`
	if !newChecker().secretCopy(base64.StdEncoding.EncodeToString(deflated(secret)), maxPeel) {
		t.Error("a Secret's copy in raw deflate wasnt found")
	}
	key := awsKey(r)
	if got := detect("aws_access_key_id = " + base64.StdEncoding.EncodeToString(deflated("[default]\naws_access_key_id = "+key+"\nregion = us-east-1\n"))); got == "" {
		t.Error("a credential in raw deflate wasnt found")
	}
}

// check that zstd stops the snapshot once its magic matched and the decoder fails, as inflate-limit when its past the budget, with a full budget and one partly spent, and as inflate-incomplete when its cut short
// the decoder refuses a frame larger than its memory limit without inflating any of it, which read as not compressed before
func TestZstdPastBudget(t *testing.T) {
	big := base64.StdEncoding.EncodeToString(zstded(t, strings.Repeat("region: us-east-1\n", (MaxInflate+(1<<20))/18)))
	if got := newChecker().checkObject(configMap(t, map[string]any{"settings": big}, nil)); got == nil || got.Rule != ruleInflate {
		t.Errorf("past a full budget: got %v, want %s", got, ruleInflate)
	}
	// a budget partly spent by a gzipped value, then zstd that fits a full one but not what is left
	gz := gzipped(strings.Repeat("owner: team-web\n", (6<<20)/16))
	mid := base64.StdEncoding.EncodeToString(zstded(t, strings.Repeat("region: us-east-1\n", (3<<20)/18)))
	if got := newChecker().checkObject(configMap(t, map[string]any{"a": gz, "b": mid}, nil)); got == nil || got.Rule != ruleInflate {
		t.Errorf("past a budget partly spent: got %v, want %s", got, ruleInflate)
	}
	if got := newChecker().checkObject(configMap(t, map[string]any{"b": mid}, nil)); got != nil {
		t.Errorf("the same zstd with a full budget: %v", got)
	}
	// cut short
	z := zstded(t, strings.Repeat("region: us-east-1\n", 4096))
	if got := newChecker().checkObject(configMap(t, map[string]any{"b": base64.StdEncoding.EncodeToString(z[:len(z)-8])}, nil)); got == nil || got.Rule != ruleIncomplete {
		t.Errorf("cut short: got %v, want %s", got, ruleIncomplete)
	}
}

// check that random base64 runs, like a trust bundle's lines, never stop the snapshot as a stream cut short, 300,000 of them and as many again starting with a zlib header
// a cut zlib stream counted on any text, about once in 60,000 runs, and a trust bundle holds thousands of runs, now it needs minCut bytes of text and its input to run out
// each run's bytes go to unpack, the step detect and secretCopy both take, a few go through detect whole
func TestRandomRunsDontStop(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 5))
	raw := make([]byte, 48)
	hits := 0
	for i := range 600_000 {
		for j := range raw {
			raw[j] = byte(r.Uint32())
		}
		// the second half starts with a zlib header, one random bytes have about once in 500 runs
		if i >= 300_000 {
			raw[0] = 0x78
			raw[1] = byte(31 - (uint16(0x78)<<8)%31)
		}
		c := newChecker()
		c.unpack(raw)
		if c.stopped() != "" {
			hits++
		}
		// every thousandth run goes through detect whole, as a certificate's line
		if i%1000 == 0 && detect("-----BEGIN CERTIFICATE-----\n"+base64.StdEncoding.EncodeToString(raw)+"\n-----END CERTIFICATE-----") == ruleIncomplete {
			hits++
		}
	}
	if hits > 0 {
		t.Fatalf("%d of 600,000 random runs stopped the check", hits)
	}
}

// check that runs of one letter or a few, like a kind's padded name, never stop the snapshot, the bytes under them can read as raw deflate that runs on to their end
func TestRepeatedRunsDontStop(t *testing.T) {
	for _, unit := range []string{"X", "x", "y", "z", "a", "ab", "abc", "Kind", "0", "AAAB", "XyZ1"} {
		for n := 40; n <= 130; n++ {
			for i := range 9 {
				// the run alone, as in a group's name between its dots, then after a kind's name
				run := strings.Repeat(unit, n/len(unit)+1)
				if i > 0 {
					run = fmt.Sprintf("Kind%03d", i) + run
				}
				if rule := detect("g000." + run + ".example.com"); rule == ruleIncomplete || rule == ruleInflate {
					t.Errorf("%d of %q after Kind%03d: %s", n, unit, i, rule)
				}
			}
		}
	}
}

// check that detect looks under as many base64 runs in one string as the collector decodes, a credential in the 200th is found
func TestManyRunsRead(t *testing.T) {
	r := rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), 7))
	var b strings.Builder
	for range 199 {
		b.WriteString(base64.StdEncoding.EncodeToString([]byte("owner: team-web, region: us-east-1")) + "\n")
	}
	key := awsKey(r)
	b.WriteString(base64.StdEncoding.EncodeToString([]byte("aws_access_key_id = " + key)))
	if detect(b.String()) == "" {
		t.Fatal("the credential in the 200th run wasnt found")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
