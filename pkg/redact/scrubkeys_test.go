// tests that Scrub, the second line behind a command's KeyHider, takes out a key's domain or name that looks like a secret, in every shape KeyHider hides, and keeps the names that only look like keys

package redact

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
)

// randomPart gives n characters drawn from set, by r
func randomPart(r *rand.Rand, set string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = set[r.IntN(len(set))]
	}
	return string(b)
}

// check that a key with a domain whose name looks like a secret, a UUID, 20 hex, 16 random characters or token-<20>, never reaches what Scrub gives, whatever error SetDrift's own code puts it in
func TestScrubKeyShapes(t *testing.T) {
	const hex, alnum = "0123456789abcdef", "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	r := rand.New(rand.NewPCG(7, 548))
	shapes := map[string]func() string{
		"uuid": func() string {
			return randomPart(r, hex, 8) + "-" + randomPart(r, hex, 4) + "-" + randomPart(r, hex, 4) + "-" + randomPart(r, hex, 4) + "-" + randomPart(r, hex, 12)
		},
		"20 hex":   func() string { return randomPart(r, hex, 20) },
		"16 alnum": func() string { return randomPart(r, alnum, 16) },
		"token":    func() string { return "token-" + randomPart(r, alnum, 20) },
	}
	inner := errors.New("boom")
	judged := 0
	for shape, part := range shapes {
		for range 200 {
			name := part()
			key := "acme.com/" + name
			// checking if KeyHider takes it for a secret, only those Scrub must hide too
			if !secretKey(key) {
				continue
			}
			judged++
			for _, err := range []error{
				fmt.Errorf("annotation %s: refused", key),
				fmt.Errorf("reading %s: %w", key, inner),
				fmt.Errorf("export: %w", fmt.Errorf("key %q is immutable", key)),
				errors.Join(inner, fmt.Errorf("label %s=x", key)),
			} {
				if got := Scrub(err); strings.Contains(got, name) {
					t.Errorf("%s: Scrub kept the key, %q", shape, got)
				}
			}
		}
	}
	if judged < 400 {
		t.Fatalf("only %d keys judged secret, the test shows little", judged)
	}
	// the words that only look like keys, an object's name holding a UID and its namespace, a path and keys of plain names, are kept
	uid := "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	for _, w := range []string{"pvc-" + uid, "shop/pvc-" + uid, "app.kubernetes.io/name", "kubernetes.io/hostname", "./out/prod/" + uid} {
		if got := Scrub(fmt.Errorf("reading %s: %w", w, inner)); !strings.Contains(got, w) {
			t.Errorf("Scrub took %q out, %q", w, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
