// tests the candidates judge, a token in prose, cut into pieces with words between, across keys, in an annotation's list, under a key written with look-alike letters, and in error text quoting a config file

package redact_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// candidateToken makes a token of n letters and digits from a fixed seed, made when the test runs so no secret scanner flags this file
func candidateToken(seed uint64, n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	r := rand.New(rand.NewPCG(seed, 548))
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	// a digit and both cases, as a random token has
	return "Q7" + string(b[2:])
}

// configMap makes a ConfigMap with the data and annotations given
func configMap(data map[string]any, annotations map[string]any) *resource.Object {
	meta := map[string]any{"name": "shop", "namespace": "shop"}
	if annotations != nil {
		meta["annotations"] = annotations
	}
	return resource.New(&unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data}})
}

// check that a token under a neutral key is hidden wherever a candidate holds it, in prose, cut with words between, across keys, in an annotation's list or under a look-alike key
func TestCandidatesHidden(t *testing.T) {
	tok := candidateToken(1, 32)
	a, b := tok[:16], tok[16:]
	for _, c := range []struct {
		name string
		o    *resource.Object
		gone []string
	}{
		{"prose", configMap(map[string]any{"note": "please use " + tok + " for the shop"}, nil), []string{tok}},
		{"cut with words between", configMap(map[string]any{"note": "part " + a + " then " + b}, nil), []string{a, b}},
		{"across keys", configMap(map[string]any{"first": a, "second": b}, nil), []string{a, b}},
		{"annotation list", configMap(map[string]any{"level": "info"}, map[string]any{"shop.acme.io/meta": "team=shop,ref=" + tok}), []string{tok}},
		{"look-alike key", configMap(map[string]any{"app.ini": "[shop]\np\u0430ssword = Hunter2Shop\n"}, nil), []string{"Hunter2Shop"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			// invoking Object, its defined in redact.go
			redact.Object(c.o)
			out, _ := json.Marshal(c.o.Object)
			for _, g := range c.gone {
				if strings.Contains(string(out), g) {
					t.Errorf("%s survived: %s", g, out)
				}
			}
		})
	}
}

// check that what reads as a name, an id or a digest is kept, a request ID under a neutral annotation, a checksum, names and quantities, and a digest list whose line starts like a byte order mark
func TestCandidatesKept(t *testing.T) {
	sum := sha256.Sum256([]byte("shop"))
	digests := "feff32d18d231719a83f2cf895f3019b9a88189b0564449e84e320740092bc3e\n" + hex.EncodeToString(sum[:]) + "\n"
	o := configMap(map[string]any{
		"images.txt": digests,
		"service":    "type ClusterIP family IPv6 requestsCPU 100m",
		"expression": "oldPodHasNodeP7SAAudience && s3ForcePathStyle",
	}, map[string]any{
		"shop.acme.io/request": "request=req_01HZX3K8M2QJ7V9T4N6P5R0W1Y",
		"checksum/config":      strings.Repeat("ab12", 16),
	})
	redact.Object(o)
	if len(o.Redactions) > 0 {
		out, _ := json.Marshal(o.Object)
		t.Errorf("redacted %v: %s", o.Redactions, out)
	}
}

// check that error text quoting a config file with a token cut across two of its lines keeps neither half, the error's and the export's judges agree
func TestCandidatesErrorText(t *testing.T) {
	tok := candidateToken(2, 32)
	a, b := tok[:16], tok[16:]
	for _, text := range []string{
		"parsing config:\nfirst = " + a + "\nsecond = " + b,
		"parsing config: bad value " + a + " near " + b,
		"parts:\n  - " + a + "\n  - " + b,
	} {
		// invoking Scrub, its defined in errtext.go
		got := redact.Scrub(errors.New(text))
		if strings.Contains(got, a) || strings.Contains(got, b) {
			t.Errorf("Scrub(%q) = %q, want neither half", text, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
