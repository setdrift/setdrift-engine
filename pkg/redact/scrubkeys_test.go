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
	// the words that only look like keys, an object's name holding a UID and its namespace, and keys of plain names, are kept
	uid := "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	for _, w := range []string{"pvc-" + uid, "shop/pvc-" + uid, "app.kubernetes.io/name", "kubernetes.io/hostname"} {
		if got := Scrub(fmt.Errorf("reading %s: %w", w, inner)); !strings.Contains(got, w) {
			t.Errorf("Scrub took %q out, %q", w, got)
		}
	}
	// a bare UUID in a path is hidden, as every judge of a key hides one, Scrub no longer skips a word for the UUID it holds
	if got := Scrub(fmt.Errorf("reading ./out/prod/%s: %w", uid, inner)); strings.Contains(got, uid) {
		t.Errorf("Scrub kept the UUID, %q", got)
	}
}

// TestVolumeIDKeys checks a volume's id under a domain, which a cluster or a cloud makes, is kept by Scrub and KeyHider alike, as a bare one is,
// while a part shaped like a secret is still hidden, a near miss of an id's shape or a secret's own shape under the same domains
func TestVolumeIDKeys(t *testing.T) {
	const uid = "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	inner := errors.New("boom")
	for _, c := range []struct {
		key, part string
		hidden    bool
	}{
		{"kubernetes.io/pvc-" + uid, "", false},
		{"disk.csi.azure.com/pvc-" + uid, "", false},
		{"pd.csi.storage.gke.io/pvc-" + uid, "", false},
		{"ebs.csi.aws.com/vol-0a1b2c3d4e5f60718", "", false},
		{"ebs.csi.aws.com/vol-0a1b2c3d", "", false},
		{"ebs.csi.aws.com/snap-0a1b2c3d4e5f60718", "", false},
		{"efs.csi.aws.com/fs-0a1b2c3d4e5f60718", "", false},
		{"efs.csi.aws.com/fsap-0a1b2c3d4e5f60718", "", false},
		{"snapshot.storage.k8s.io/snapcontent-" + uid, "", false},
		{"acme.com/" + uid, uid, true},
		{"kubernetes.io/pvc-0a1b2c3d4e5f60718293a4b5", "pvc-0a1b2c3d4e5f60718293a4b5", true},
		{"kubernetes.io/pvc-" + uid + "-k9Xq2mZ7vB4nL8wR", "pvc-" + uid + "-k9Xq2mZ7vB4nL8wR", true},
		{"ebs.csi.aws.com/vol-0a1b2c3d4e5f607182", "vol-0a1b2c3d4e5f607182", true},
		{"ebs.csi.aws.com/vol-k9Xq2mZ7vB4nL8wR", "vol-k9Xq2mZ7vB4nL8wR", true},
		{"ebs.csi.aws.com/vol-AKIAIOSFODNN7EXAMPLE", "vol-AKIAIOSFODNN7EXAMPLE", true},
		{"disk.csi.azure.com/ghp_16C7e42F292c6912E7710c838347Ae178B4a", "ghp_16C7e42F292c6912E7710c838347Ae178B4a", true},
	} {
		if got := secretKey(c.key); got != c.hidden {
			t.Errorf("secretKey(%q) = %v, want %v", c.key, got, c.hidden)
		}
		got := Scrub(fmt.Errorf("reading %s: %w", c.key, inner))
		if c.hidden && strings.Contains(got, c.part) {
			t.Errorf("Scrub kept %q of %q, %q", c.part, c.key, got)
		}
		if !c.hidden && !strings.Contains(got, c.key) {
			t.Errorf("Scrub took %q out, %q", c.key, got)
		}
		h := NewKeyHider("shop")
		h.AddKey(c.key)
		shown := h.Hide("annotation " + c.key + " on pv/shop, " + c.key[strings.Index(c.key, "/")+1:])
		if c.hidden && strings.Contains(shown, c.part) {
			t.Errorf("KeyHider kept %q of %q, %q", c.part, c.key, shown)
		}
		if !c.hidden && !strings.Contains(shown, c.key) {
			t.Errorf("KeyHider hid %q, %q", c.key, shown)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
