// tests that every way SetDrift judges a key or a name, KeyHider, Labeler, Label, a path, Scan and Scrub, hides the same keys and keeps the same ones, over one corpus
// a key two of them judge apart is shown raw by one, like an AWS secret access key KeyHider once split on its slashes while the snapshot hid it

package redact

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

// parityCase is a key, the part of it that must never be shown when it holds a secret, and whether it does
type parityCase struct {
	name, key, secret string
}

// keyParityCorpus are the keys each judge must agree on, secrets with slashes, base64, JWTs and keys glued to text, and the volume ids a cluster or a cloud makes, which are kept
func keyParityCorpus() []parityCase {
	const uid = "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	const aws1, aws2 = "je7MtGbClwBF/2Zp9Utk/h3yCo8nvbEXAMPLEKEY", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	const b64 = "q8Xv+Lm9/Rk4Wc7+Np3Hb6Yd/Zt2"
	// a JWT, and one whose signature is written in standard base64, with + and /, as some issuers do
	const jwt = "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.dBjftJeZ4CVPmB92K27uhbUJU1p1r"
	const jwtStd = "eyJhbGci/iJIUzI1NiJ9.eyJ/dWIiOiIx+jM0In0.dBjftJeZ4CVP/B92K27uhbUJ/1p1r+wW1gFWFOEjXk"
	return []parityCase{
		{"aws secret key", aws1, aws1},
		{"aws secret key, other", aws2, aws2},
		{"aws secret key under a domain", "acme.com/" + aws1, aws1},
		{"aws secret key after a path", "acme.com/shop/" + aws2, aws2},
		{"aws secret key with no slash, after a claim's id", "kubernetes.io/pvc-" + uid + "/wJalrXUtnFEMI+K7MDENG+bPxRfiCYEXAMPLEKEY", "wJalrXUtnFEMI+K7MDENG+bPxRfiCYEXAMPLEKEY"},
		{"base64 with + and /", b64, b64},
		{"base64 with + and / under a domain", "acme.com/" + b64, b64},
		{"base64 padded", "acme.com/Lm9Rk4Wc/7Np3Hb6Yd+Zq8xT2v==", "Lm9Rk4Wc/7Np3Hb6Yd+Zq8xT2v"},
		{"jwt in standard base64", jwtStd, jwtStd},
		{"jwt under a path", "acme.com/" + strings.ReplaceAll(jwt, ".", "/"), strings.ReplaceAll(jwt, ".", "/")},
		{"key glued to text", "shop" + aws2, aws2},
		{"key glued to text with a slash", "acme.com/shop-k9Xq2mZ7/vB4nL8wR3tY6", "k9Xq2mZ7/vB4nL8wR3tY6"},
		{"key glued to a volume id", "ebs.csi.aws.com/vol-0123456789abcdef0/k9Xq2mZ7/vB4nL8wR3tY6", "k9Xq2mZ7/vB4nL8wR3tY6"},
		{"secret after a claim's id", "kubernetes.io/pvc-" + uid + "/" + aws1, aws1},
		{"claim under a domain", "kubernetes.io/pvc-" + uid, ""},
		{"claim", "pvc-" + uid, ""},
		{"snapshot content", "snapshot.storage.k8s.io/snapcontent-" + uid, ""},
		{"ebs volume", "ebs.csi.aws.com/vol-0123456789abcdef0", ""},
		{"ebs snapshot", "ebs.csi.aws.com/snap-0123456789abcdef0", ""},
		{"efs file system", "efs.csi.aws.com/fs-0123456789abcdef0", ""},
		{"efs access point", "efs.csi.aws.com/fsap-0123456789abcdef0", ""},
		{"two ids", "efs.csi.aws.com/fs-0123abcd/fsap-0123456789abcdef0", ""},
		{"vpc resource", "vpc.amazonaws.com/PrivateIPv4Address", ""},
	}
}

// parityJudges are the ways a key is judged, each giving back the text it shows for the key and whether it flagged it
var parityJudges = map[string]func(k string) (shown string, flagged bool){
	"KeyHider": func(k string) (string, bool) {
		h := NewKeyHider("shop")
		h.AddKey(k)
		_, ok := h.StandIn(k)
		// the key whole and the name of a key with a domain alone, as a text can show each
		name := k
		if c := domainCut(k); c >= 0 {
			name = k[c+1:]
		}
		return h.Hide("annotation " + k + " on pv/shop, " + name), ok
	},
	"Labeler.Key": func(k string) (string, bool) {
		var l Labeler
		s := l.Key(k)
		return s, s != k
	},
	"Label": func(k string) (string, bool) {
		s := Label(k)
		return s, s != k
	},
	"Labeler.PathIn": func(k string) (string, bool) {
		var l Labeler
		s := l.PathIn(map[string]any{"metadata": map[string]any{"annotations": map[string]any{k: "x"}}}, "metadata.annotations."+k)
		return s, s != "metadata.annotations."+k
	},
	"Scan": func(k string) (string, bool) {
		hits := Scan(map[string]any{"metadata": map[string]any{"annotations": map[string]any{k: "x"}}})
		var shown []string
		for _, h := range hits {
			shown = append(shown, h.Path)
		}
		return strings.Join(shown, " "), len(hits) > 0
	},
	"Scrub": func(k string) (string, bool) {
		// the key is a word on its own, with a space either side, so Scrub judges the same word the others do
		// scrubKeys is Scrub before its UUID pass, which keeps a UUID only where error text names a resource (errorUUIDs in identifier.go)
		s := scrubKeys(fmt.Errorf("reading %s for shop: %w", k, errors.New("boom")))
		return s, !strings.Contains(s, k)
	},
}

// check that every judge hides a key that holds a secret, never showing the secret, and keeps a key that doesnt, so no output shows a key another hides
func TestKeyJudgesAgree(t *testing.T) {
	for _, c := range keyParityCorpus() {
		for judge, j := range parityJudges {
			shown, flagged := j(c.key)
			switch {
			case c.secret != "" && showsPiece(shown, c.secret):
				t.Errorf("%s: %s showed the secret of %q, or a piece of it, %q", c.name, judge, c.key, shown)
			case c.secret != "" && !flagged && judge != "Scrub":
				t.Errorf("%s: %s didnt flag %q", c.name, judge, c.key)
			case c.secret == "" && flagged:
				t.Errorf("%s: %s hid %q, which the other judges keep, %q", c.name, judge, c.key, shown)
			}
		}
	}
}

// check that random AWS secret access keys and base64url tokens, 40 characters with their + and / or - and _, in every wrapper the differential corpus has, are hidden by every judge and never shown by one
// a key with no digit is judged too, one in a thousand AWS keys draws none (lettersToken in label.go)
func TestKeyJudgesAgreeOnAWSKeys(t *testing.T) {
	r := rand.New(rand.NewPCG(548, 7))
	slashed, noDigit := 0, 0
	for i := range 200 {
		set := diffB64
		if i%4 == 3 {
			set = diffURL
		}
		secret := randomPart(r, set, 40)
		// every tenth key is drawn with no digit
		if i%10 == 9 {
			secret = randomPart(r, diffAlph, 40)
			noDigit++
		}
		if strings.Contains(secret, "/") {
			slashed++
		}
		for _, wn := range slices.Sorted(mapKeys(diffWrappers)) {
			k := diffWrappers[wn](secret)
			hid, shown := judgeAll(k)
			if len(hid) != len(diffJudges) {
				t.Errorf("%s: only %v hid %q", wn, hid, k)
			}
			for j, s := range shown {
				if showsPiece(s, secret) || showsPiece(s, strings.ReplaceAll(secret, "/", `\/`)) {
					t.Errorf("%s: %s showed %q, %q", wn, j, k, s)
				}
			}
		}
	}
	if slashed < 60 || noDigit < 20 {
		t.Fatalf("only %d keys held a slash and %d no digit, the test shows little", slashed, noDigit)
	}
}

// showsPiece tells if a text shows a secret, or a piece of it between its slashes, dots and pluses of 10 or more characters, which a judge that split the secret could leave
func showsPiece(text, secret string) bool {
	if strings.Contains(text, secret) {
		return true
	}
	for _, p := range strings.FieldsFunc(secret, func(r rune) bool { return r == '/' || r == '.' || r == '+' }) {
		if len(p) >= 10 && strings.Contains(text, p) {
			return true
		}
	}
	return false
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
