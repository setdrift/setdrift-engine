// tests that every judge of a key or a word, KeyHider, Labeler, Label, a path, Scan, SiblingLabels and Scrub, hides or keeps each input the same way
// the corpus crosses every secret type with every wrapper a key or a word of an error can put it in, and a fuzz target starts from it

package redact

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// diffJudges are every caller that judges a key or a word, each giving back the text it shows and whether it hid anything, parityJudges and the rest
var diffJudges = func() map[string]func(k string) (string, bool) {
	out := map[string]func(k string) (string, bool){
		"Labeler.Label": func(k string) (string, bool) {
			var l Labeler
			s := l.Label(k)
			return s, s != k
		},
		"SiblingLabels": func(k string) (string, bool) {
			s, ok := SiblingLabels([]string{k})[k]
			if !ok {
				s = k
			}
			return s, ok
		},
		"SafePath": func(k string) (string, bool) {
			s := SafePath(k)
			return s, s != k
		},
	}
	for name, j := range parityJudges {
		out[name] = j
	}
	return out
}()

// the expectation for an input, a secret every judge hides without showing a piece, a name every judge keeps, or only that they agree
const (
	wantHidden = iota
	wantKept
	wantAgree
)

// diffCase is one input, what it must be, and the secret in it when it holds one
type diffCase struct {
	name, input, secret string
	want                int
}

const (
	diffUID  = "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	diffHex  = "0123456789abcdef"
	diffB64  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	diffURL  = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	diffAN   = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	diffAlph = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz+/"
)

// diffSecrets gives the secret types, each drawn by r, fixed ones first
func diffSecrets(r *rand.Rand) map[string]string {
	withDigit := func(set string, n int) string {
		s := randomPart(r, set, n)
		for !strings.ContainsAny(s, "0123456789") {
			s = randomPart(r, set, n)
		}
		return s
	}
	slashed := func(set string, n int) string {
		s := withDigit(set, n)
		for !strings.Contains(s, "/") {
			s = withDigit(set, n)
		}
		return s
	}
	noDigit := randomPart(r, diffAlph, 40)
	for !strings.Contains(noDigit, "/") {
		noDigit = randomPart(r, diffAlph, 40)
	}
	return map[string]string{
		"aws secret key":            "je7MtGbClwBF/2Zp9Utk/h3yCo8nvbEXAMPLEKEY",
		"aws secret key, random":    slashed(diffB64, 40),
		"aws secret key, no slash":  "wJalrXUtnFEMI+K7MDENG+bPxRfiCYEXAMPLEKEY",
		"base64 padded":             slashed(diffB64, 30) + "==",
		"base64url":                 withDigit(diffURL, 43),
		"hex token":                 withDigit(diffHex, 40),
		"hex token, short":          withDigit(diffHex, 20),
		"hex token, sha256 long":    withDigit(diffHex, 64),
		"jwt":                       "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.dBjftJeZ4CVPmB92K27uhbUJU1p1r",
		"github token":              "ghp_" + withDigit(diffAN, 36),
		"api key":                   withDigit(diffAN, 32),
		"base64 with no digit":      noDigit,
		"base64 with no digit, fix": "hvqmsiLdETQwRpZk/XyBnaJcUfoTrGWe+HsMLlDvqY",
	}
}

// diffWrappers are the places a key or a word can hold a secret, each taking the secret and giving back the input
var diffWrappers = map[string]func(s string) string{
	"bare":                   func(s string) string { return s },
	"domain-led":             func(s string) string { return "acme.com/" + s },
	"path segments":          func(s string) string { return "shop/config/" + s },
	"domain and path":        func(s string) string { return "acme.com/shop/" + s },
	"rooted path":            func(s string) string { return "/var/run/shop/" + s },
	"after a uuid and slash": func(s string) string { return diffUID + "/" + s },
	"after a uuid and dash":  func(s string) string { return diffUID + "-" + s },
	"subscription":           func(s string) string { return "subscriptions/" + diffUID + "/" + s },
	"glued before":           func(s string) string { return "shop" + s },
	"glued after":            func(s string) string { return s + "shop" },
	"glued with a dash":      func(s string) string { return "shop-" + s },
	"url path":               func(s string) string { return "https://acme.com/shop/" + s + "/orders" },
	"url query":              func(s string) string { return "https://acme.com/shop?token=" + s },
	"json escaped":           func(s string) string { return strings.ReplaceAll("acme.com/shop/"+s, "/", `\/`) },
	"arm resource id": func(s string) string {
		return "/subscriptions/" + diffUID + "/resourceGroups/shop/providers/Microsoft.KeyVault/vaults/" + s
	},
	"pvc name":            func(s string) string { return "pvc-" + diffUID + "/" + s },
	"pvc under a domain":  func(s string) string { return "kubernetes.io/pvc-" + diffUID + "/" + s },
	"pvc glued with dash": func(s string) string { return "pvc-" + diffUID + "-" + s },
}

// diffNames are inputs that hold no secret, every judge keeps a name, and agrees on the rest
var diffNames = []diffCase{
	{name: "claim", input: "pvc-" + diffUID, want: wantKept},
	{name: "claim under a domain", input: "kubernetes.io/pvc-" + diffUID, want: wantKept},
	{name: "snapshot content", input: "snapshot.storage.k8s.io/snapcontent-" + diffUID, want: wantKept},
	{name: "ebs volume", input: "ebs.csi.aws.com/vol-0123456789abcdef0", want: wantKept},
	{name: "efs access point", input: "efs.csi.aws.com/fsap-0123456789abcdef0", want: wantKept},
	{name: "vpc resource", input: "vpc.amazonaws.com/PrivateIPv4Address", want: wantKept},
	{name: "label", input: "app.kubernetes.io/name", want: wantKept},
	{name: "last applied", input: "kubectl.kubernetes.io/last-applied-configuration", want: wantKept},
	{name: "words key", input: "previousSnapshotSha256", want: wantKept},
	{name: "policy name", input: "AmazonEKSWorkerNodePolicy", want: wantKept},
	{name: "kubelet path", input: "/var/lib/kubelet/pods", want: wantKept},
	// the digest rule, a hex digest is kept only behind its algorithm, sha256: or @sha256:, or after a field that names a digest, so restore keeps image digests and checksums
	{name: "image digest", input: "sha256:" + strings.Repeat("9f86d081884c7d65", 4), want: wantKept},
	{name: "image reference digest", input: "shop@sha256:" + strings.Repeat("9f86d081884c7d65", 4), want: wantKept},
	{name: "registry image digest", input: "acme.com/shop/web@sha256:" + strings.Repeat("9f86d081884c7d65", 4), want: wantKept},
	{name: "sha1 digest", input: "sha1:" + strings.Repeat("9f86d08188", 4), want: wantKept},
	{name: "digest field", input: "digest=" + strings.Repeat("9f86d081884c7d65", 4), want: wantKept},
	{name: "checksum field", input: "checksum:" + strings.Repeat("9f86d081884c7d65", 4), want: wantKept},
	// bare hex isnt provably a digest, so its hidden everywhere, as is a digest of the wrong length for its algorithm
	{name: "bare 64 hex", input: strings.Repeat("9f86d081884c7d65", 4), secret: strings.Repeat("9f86d081884c7d65", 4), want: wantHidden},
	{name: "bare 20 hex", input: "9f86d081884c7d65a1b2", secret: "9f86d081884c7d65a1b2", want: wantHidden},
	{name: "sha256 of the wrong length", input: "sha256:9f86d081884c7d65a1b2", secret: "9f86d081884c7d65a1b2", want: wantHidden},
	{name: "hex after a field that isnt a digest", input: "token=" + strings.Repeat("9f86d081884c7d65", 4), secret: strings.Repeat("9f86d081884c7d65", 4), want: wantHidden},
	{name: "uuid", input: diffUID, want: wantAgree},
	{name: "arm resource id", input: "/subscriptions/" + diffUID + "/resourceGroups/shop", want: wantAgree},
}

// diffCorpus gives every secret type crossed with every wrapper, then the names
func diffCorpus(seed uint64) []diffCase {
	r := rand.New(rand.NewPCG(seed, 548))
	var out []diffCase
	secrets := diffSecrets(r)
	for _, st := range slices.Sorted(mapKeys(secrets)) {
		for _, wn := range slices.Sorted(mapKeys(diffWrappers)) {
			s := secrets[st]
			out = append(out, diffCase{name: st + ", " + wn, input: diffWrappers[wn](s), secret: s, want: wantHidden})
		}
	}
	return append(out, diffNames...)
}

// mapKeys gives back the keys of a map, for sorting
func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// judgeAll runs every judge over an input and gives back the judges that hid something and what each showed
func judgeAll(in string) (hid []string, shown map[string]string) {
	shown = map[string]string{}
	for _, name := range slices.Sorted(mapKeys(diffJudges)) {
		s, flagged := diffJudges[name](in)
		shown[name] = s
		if flagged {
			hid = append(hid, name)
		}
	}
	return hid, shown
}

// check that every judge hides each secret in every wrapper without showing a piece of it, keeps each name, and agrees on the rest
func TestKeyJudgesDiffer(t *testing.T) {
	for _, seed := range []uint64{1, 2, 3, 4, 5, 6, 7, 8} {
		for _, c := range diffCorpus(seed) {
			hid, shown := judgeAll(c.input)
			switch c.want {
			case wantHidden:
				if len(hid) != len(diffJudges) {
					t.Errorf("%s: only %v hid %q", c.name, hid, c.input)
				}
				for j, s := range shown {
					if showsPiece(s, c.secret) || showsPiece(s, strings.ReplaceAll(c.secret, "/", `\/`)) {
						t.Errorf("%s: %s showed a piece of %q, %q", c.name, j, c.input, s)
					}
				}
			case wantKept:
				if len(hid) != 0 {
					t.Errorf("%s: %v hid %q, every judge must keep it", c.name, hid, c.input)
				}
			default:
				if len(hid) != 0 && len(hid) != len(diffJudges) {
					t.Errorf("%s: only %v hid %q", c.name, hid, c.input)
				}
			}
		}
	}
}

// keyAlphabet tells if a string is made of the characters a key or a word of an error holds, the ones the key judges split and judge, not the value patterns
func keyAlphabet(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(alnum(c) || strings.IndexByte(`._/+=:@\-~`, c) >= 0) {
			return false
		}
	}
	return true
}

// fuzz that every judge hides or keeps any key the same way, from the corpus
func FuzzKeyJudgesAgree(f *testing.F) {
	for _, c := range diffCorpus(1) {
		f.Add(c.input)
	}
	f.Fuzz(func(t *testing.T, in string) {
		// a word of an error is one token, so only inputs of the key alphabet are judged, the value patterns judge the rest, and a stand-in in the input reads as hidden
		// a URL with its scheme is Scrub's to take apart, its path and query left out (errclass), no key holds one
		if in == "" || len(in) > 300 || !utf8.ValidString(in) || !keyAlphabet(in) || strings.Contains(in, Placeholder) || strings.Contains(in, standIn) || strings.Contains(in, "://") {
			return
		}
		// a word a value's shape takes, an assignment like token=x, a query or userinfo, is Scrub's value layer, Message and the patterns, which no key judge runs (keptShapes in keptwords.go)
		if keptShapes("reading "+in+" for shop") != "reading "+in+" for shop" {
			return
		}
		hid, shown := judgeAll(in)
		if len(hid) != 0 && len(hid) != len(diffJudges) {
			t.Errorf("only %v hid %q, shown %v", hid, in, shown)
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
