// tests that the collector and the gatekeeper judge the vendors' example keys, and real keys beside or around them, as the vectors the platform's ingest scan is held to say
// the same file is in setdrift/setdrift, modules/ingest/internal/credscan/testdata/examples_parity.json, so both repos check the same 62 verdicts

package redactparity_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
)

// parityEncoded is a stand-in for the base64, or the base64 of gzip, of what it holds
var parityEncoded = regexp.MustCompile(`\{(GZ)?B64:([^{}]*)\}`)

// parityFill fills in a vector's stand-ins: {EX0} to {EX3} the examples, {EXF} the first with one letter changed, {KEY} an AWS key of the same shape, {PW} a password, and the encoded ones
// each is put together here, so the file holds no credential
func parityFill(s string) string {
	r := strings.NewReplacer(
		"{EX0}", vendorExamples[0], "{EX1}", vendorExamples[1], "{EX2}", vendorExamples[2], "{EX3}", vendorExamples[3],
		"{EXF}", strings.Replace(vendorExamples[0], "EXAMPLE", "EXAMPLF", 1),
		"{KEY}", "AKIA"+"Q7RZ2XKM4PWT6NVB", "{PW}", "Z7pq"+"R2xv9LmN4kTw")
	s = r.Replace(s)
	return parityEncoded.ReplaceAllStringFunc(s, func(m string) string {
		g := parityEncoded.FindStringSubmatch(m)
		raw := []byte(g[2])
		// checking if its gzip under the base64
		if g[1] != "" {
			var b bytes.Buffer
			z := gzip.NewWriter(&b)
			_, _ = z.Write(raw)
			_ = z.Close()
			raw = b.Bytes()
		}
		return base64.StdEncoding.EncodeToString(raw)
	})
}

// parityFillAll fills in the stand-ins of every key and string of a manifest
func parityFillAll(v any) any {
	switch x := v.(type) {
	case string:
		return parityFill(x)
	case []any:
		for i := range x {
			x[i] = parityFillAll(x[i])
		}
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[parityFill(k)] = parityFillAll(e)
		}
		return out
	}
	return v
}

// check each vector: the gatekeeper's verdict on the manifest as it is, whether the collector replaces a value, and that the gatekeeper passes what the collector sends
// so a real key the gatekeeper would refuse is never kept by the collector, a CRD's description included, and an example the gatekeeper passes is kept
func TestPlatformExamplesParity(t *testing.T) {
	b, err := os.ReadFile("testdata/examples_parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Vectors []struct {
			Name             string
			Manifest         map[string]any
			Quarantine       bool
			CollectorRedacts bool
		}
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Vectors) != 62 {
		t.Fatalf("%d vectors, want the 62 the platform checks", len(doc.Vectors))
	}
	now := time.Now()
	for _, v := range doc.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			obj := parityFillAll(v.Manifest).(map[string]any)
			// checking the vector holds what it says, every stand-in filled in
			if m, _ := json.Marshal(obj); strings.Contains(string(m), "{EX") || strings.Contains(string(m), "{KEY}") || strings.Contains(string(m), "{PW}") {
				t.Fatalf("a stand-in wasnt filled in: %s", m)
			}
			got := direct(t, now, obj)
			if (got != nil) != v.Quarantine {
				t.Errorf("the gatekeeper on it as it is: %v, the file says quarantine %v", got, v.Quarantine)
			}
			s := memSnapshot(t, now, obj)
			redacted := len(s.GetResources()) != 1 || len(s.GetResources()[0].GetRedactions()) > 0
			if redacted != v.CollectorRedacts {
				t.Errorf("the collector replaced a value: %v, the file says %v", redacted, v.CollectorRedacts)
			}
			// a value the gatekeeper refuses is one the collector replaces
			if v.Quarantine && !redacted {
				t.Error("the collector kept what the gatekeeper refuses")
			}
			if _, got := contract.Check(t.Context(), gapBody(t, s), now); got != nil {
				t.Errorf("the gatekeeper locked down on what the collector sent: %v", got)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
