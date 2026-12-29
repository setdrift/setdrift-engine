// tests that one manifest cant make the check inflate without end, and that a check that runs too long or would inflate too much stops the snapshot

package contract

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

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
		ann[fmt.Sprintf("shop.example.com/k%02d", i)] = gzipped(gzipped(strings.Repeat("a", 4<<20)))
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
