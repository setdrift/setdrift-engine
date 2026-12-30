// tests that a KeyHider hides a secret-looking key in every form and place a text can show it, keeps other keys, and numbers the keys apart and the same way as keys are added

package redact

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// hiderTok is a random-looking, made-up key part, as an access key named after a secret would be
const hiderTok = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"

// standInRe matches a stand-in
var standInRe = regexp.MustCompile(`redacted-key-[1-9][0-9]{5}`)

// check that every shape of key holding a secret-looking part, in every form a text writes it and every place it sits in, comes out as one stand-in and never as the part
func TestKeyHiderForms(t *testing.T) {
	keys := []string{
		hiderTok,
		"acme.com/" + hiderTok,
		"alb.ingress.kubernetes.io/conditions." + hiderTok,
		hiderTok + ".acme.com/name",
		"service.beta.kubernetes.io/aws-load-balancer-" + hiderTok,
		hiderTok + ".env",
		"API_" + hiderTok,
		"x_" + hiderTok + "-y",
	}
	forms := map[string]func(string) string{
		"raw":          func(k string) string { return k },
		"json pointer": func(k string) string { return strings.ReplaceAll(k, "/", "~1") },
		"table cell":   func(k string) string { return TableCell(k) },
		"json string": func(k string) string {
			b, _ := json.Marshal(k)
			return string(b[1 : len(b)-1])
		},
		"query":  url.QueryEscape,
		"quoted": strconv.Quote,
		"printf": func(k string) string { return fmt.Sprintf("%q", k) },
	}
	places := []string{"%s", "label %s removed", "`%s`", "'%s'", "(%s)", "%s, %s", "/metadata/annotations/%s", "%s:", "| %s |", "%s\n%s", "x=%s;"}
	runs, failed := 0, 0
	for _, k := range keys {
		for fname, form := range forms {
			for _, place := range places {
				runs++
				h := NewKeyHider("salt")
				h.AddKey(k)
				// a key that holds the key, and one inside it, so the longest-first order is tried with each
				h.AddKey(k + "-more")
				in := strings.ReplaceAll(place, "%s", form(k))
				out := h.Hide(in)
				stand, ok := h.StandIn(k)
				if strings.Contains(out, hiderTok) || !ok || !strings.Contains(out, stand) {
					failed++
					t.Errorf("%s, %s, %q: got %q, want %s and no key", k, fname, in, out, stand)
				}
				// the part of a domain/name key that looks like a secret, shown alone, as a text naming only the name does
				if i := strings.LastIndex(k, "/"); i > 0 && fname == "raw" {
					part := k[i+1:]
					if got := h.Hide("name " + part + " set"); strings.Contains(got, hiderTok) {
						failed++
						t.Errorf("%s: its name shown alone came out %q", k, got)
					}
				}
				if more, _ := h.StandIn(k + "-more"); strings.Contains(out, more) {
					t.Errorf("%s, %s: %q took the longer key's stand-in, got %q", k, fname, in, out)
				}
			}
		}
	}
	t.Logf("%d cases, %d failed", runs, failed)
}

// check that a key holding another is replaced whole, whichever is added first, and either one alone takes its own stand-in
func TestKeyHiderLongestFirst(t *testing.T) {
	short := "acme.com/" + hiderTok
	pairs := [][2]string{
		{short, short + "-backup"},
		{short, "x-" + short},
		{hiderTok, "acme.com/" + hiderTok},
		{hiderTok, hiderTok + hiderTok},
	}
	for _, p := range pairs {
		for _, order := range [][2]string{p, {p[1], p[0]}} {
			h := NewKeyHider("salt")
			h.AddKey(order[0])
			h.AddKey(order[1])
			long, _ := h.StandIn(p[1])
			if got := h.Hide("is " + p[1] + "."); got != "is "+long+"." {
				t.Errorf("%v: got %q, want the long key whole as %s", order, got, long)
			}
			sh, _ := h.StandIn(p[0])
			if got := h.Hide("is " + p[0] + "."); got != "is "+sh+"." {
				t.Errorf("%v: got %q, want %s", order, got, sh)
			}
		}
	}
}

// check that keys which dont look like secrets are kept, as their names tell a person where to look
func TestKeyHiderKeepsPlainKeys(t *testing.T) {
	plain := []string{
		"vpc.amazonaws.com/PrivateIPv4Address",
		"app.kubernetes.io/name",
		"service.beta.kubernetes.io/aws-load-balancer-scheme",
		"networking.gke.io/v1beta1.FrontendConfig",
		"kubernetes.io/ingress.class",
		"password",
		"config.yaml",
	}
	h := NewKeyHider("salt")
	for _, k := range plain {
		h.AddKey(k)
	}
	text := strings.Join(plain, " ")
	if got := h.Hide(text); got != text {
		t.Errorf("got %q, want the keys kept", got)
	}
}

// randomKeys gives n random-looking keys that look like secrets, the same on every run
func randomKeys(n int, seed uint64) []string {
	r := rand.New(rand.NewPCG(seed, seed))
	const letters, digits = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", "0123456789"
	var ks []string
	for range n {
		// letters with a digit every third, like hiderTok, as a generated token is
		b := make([]byte, 24)
		for i := range b {
			if i%3 == 2 {
				b[i] = digits[r.IntN(len(digits))]
			} else {
				b[i] = letters[r.IntN(len(letters))]
			}
		}
		ks = append(ks, "acme.com/"+string(b))
	}
	return ks
}

// check that thousands of keys each get their own stand-in, with numbers two keys hash to taken in turn, and the same stand-ins whatever order the keys come in
func TestKeyHiderUnique(t *testing.T) {
	ks := randomKeys(5000, 1)
	a, b := NewKeyHider("salt"), NewKeyHider("salt")
	for i := range ks {
		a.AddKey(ks[i])
		b.AddKey(ks[len(ks)-1-i])
	}
	seen := map[string]string{}
	shared := 0
	for _, k := range ks {
		s, ok := a.StandIn(k)
		if !ok || !standInRe.MatchString(s) || len(s) != len("redacted-key-123456") {
			t.Fatalf("%s: got %q", k, s)
		}
		if other, dup := seen[s]; dup {
			t.Fatalf("%s and %s both got %s", k, other, s)
		}
		seen[s] = k
		if s2, _ := b.StandIn(k); s2 != s {
			t.Errorf("%s: %s in one order, %s in the other", k, s, s2)
		}
		if n, _ := a.keyNumber(k); "redacted-key-"+strconv.FormatUint(n, 10) != s {
			shared++
		}
	}
	// 5000 keys in 900000 numbers share about 14, so the next-free path is taken
	if shared == 0 {
		t.Errorf("no two keys hashed to one number, the next-free path wasnt tried")
	}
	t.Logf("%d keys took the next free number", shared)
}

// check that the highest number goes round to the lowest when its taken, so a stand-in always has six digits
func TestKeyHiderWraps(t *testing.T) {
	low, span := standInRange()
	if low != 100000 || low+span-1 != 999999 {
		t.Fatalf("got %d to %d", low, low+span-1)
	}
	n := low + span - 1
	if next := low + (n-low+1)%span; next != low {
		t.Errorf("after %d got %d, want %d", n, next, low)
	}
}

// check that adding keys never renumbers the keys already there, short of two keys sharing a number, which TestKeyHiderUnique counts
func TestKeyHiderStable(t *testing.T) {
	ks := randomKeys(200, 2)
	h := NewKeyHider("salt")
	before := map[string]string{}
	for _, k := range ks[:50] {
		h.AddKey(k)
	}
	for _, k := range ks[:50] {
		before[k], _ = h.StandIn(k)
	}
	text := h.Hide(strings.Join(ks[:50], "\n"))
	for _, k := range ks[50:] {
		h.AddKey(k)
		// a key added after a hide is hidden in the next
		if got := h.Hide(k); strings.Contains(got, k) {
			t.Fatalf("%s added late wasnt hidden, got %q", k, got)
		}
	}
	for k, s := range before {
		if got, _ := h.StandIn(k); got != s {
			t.Errorf("%s was %s, %s after keys were added", k, s, got)
		}
	}
	if again := h.Hide(strings.Join(ks[:50], "\n")); again != text {
		t.Errorf("the same text hid differently after keys were added")
	}
}

// check that the salt sets the numbers, so another output's stand-ins tell nothing, and that a number isnt a plain hash of the key, which anyone could work out from a guess
func TestKeyHiderSalted(t *testing.T) {
	ks := randomKeys(100, 3)
	a, b := NewKeyHider("one"), NewKeyHider("two")
	same, plain := 0, 0
	low, span := standInRange()
	for _, k := range ks {
		a.AddKey(k)
		b.AddKey(k)
		sa, _ := a.StandIn(k)
		sb, _ := b.StandIn(k)
		if sa == sb {
			same++
		}
		sum := sha256.Sum256([]byte(k))
		if sa == "redacted-key-"+strconv.FormatUint(low+binary.BigEndian.Uint64(sum[:8])%span, 10) {
			plain++
		}
	}
	if same > 1 || plain > 1 {
		t.Errorf("%d of %d keys numbered the same under two salts, %d as a plain hash", same, len(ks), plain)
	}
}

// check the objects keys are found at any depth, in map keys, key fields and finalizers, and not in other values
func TestKeyHiderObject(t *testing.T) {
	var obj map[string]any
	js := `{"metadata": {"annotations": {"acme.com/` + hiderTok + `A": "x"}, "labels": {"B` + hiderTok + `": "y"}, "finalizers": ["acme.com/C` + hiderTok + `"]},
		"data": {"D` + hiderTok + `.env": "z"},
		"spec": {"taints": [{"key": "E` + hiderTok + `", "value": "v"}], "affinity": {"nodeSelectorTerms": [{"matchExpressions": [{"key": "F` + hiderTok + `"}]}]}},
		"status": {"value": "G` + hiderTok + `"}}`
	if err := json.Unmarshal([]byte(js), &obj); err != nil {
		t.Fatal(err)
	}
	h := NewKeyHider("salt")
	h.AddObject(obj)
	h2 := NewKeyHider("salt")
	h2.AddManifest(js)
	for _, p := range []string{"A", "B", "C", "D", "E", "F"} {
		for _, k := range []string{"acme.com/" + hiderTok + p, p + hiderTok, "acme.com/" + p + hiderTok, p + hiderTok + ".env"} {
			if strings.Contains(js, `"`+k+`"`) {
				if _, ok := h.StandIn(k); !ok {
					t.Errorf("%s wasnt found", k)
				}
				if _, ok := h2.StandIn(k); !ok {
					t.Errorf("%s wasnt found in the manifest", k)
				}
			}
		}
	}
	if _, ok := h.StandIn("G" + hiderTok); ok {
		t.Errorf("a status value was taken as a key")
	}
	h.AddManifest("not json")
	h.AddManifest(`["a list"]`)
}

// check that a nil KeyHider adds nothing and gives back what its given, and that its Writer hides each write and reports the length given
func TestKeyHiderNilAndWriter(t *testing.T) {
	var nh *KeyHider
	nh.AddKey(hiderTok)
	nh.AddObject(map[string]any{hiderTok: 1})
	nh.AddManifest(`{}`)
	if nh.Hide("a "+hiderTok) != "a "+hiderTok || string(nh.HideBytes([]byte("b"))) != "b" {
		t.Errorf("a nil KeyHider changed text")
	}
	if s, ok := nh.StandIn(hiderTok); ok || s != hiderTok {
		t.Errorf("a nil KeyHider gave a stand-in")
	}
	h := NewKeyHider("salt")
	h.AddKey("acme.com/" + hiderTok)
	var buf bytes.Buffer
	w := h.Writer(&buf)
	msg := []byte("label acme.com/" + hiderTok + " removed\n")
	if n, err := w.Write(msg); err != nil || n != len(msg) {
		t.Errorf("got %d, %v, want %d", n, err, len(msg))
	}
	if strings.Contains(buf.String(), hiderTok) || !standInRe.MatchString(buf.String()) {
		t.Errorf("got %q", buf.String())
	}
	if !slices.Contains(keyForms("a/b"), "a~1b") {
		t.Errorf("keyForms lost the JSON pointer form")
	}
}

// check that a key is hidden only as a whole token, never inside a longer name like a claim data-<key> or a file <key>-0.yaml, and that a playbook's commands and code spans are kept
func TestKeyHiderWholeTokens(t *testing.T) {
	const key = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b"
	h := NewKeyHider("salt")
	h.AddKey(key)
	stand, ok := h.StandIn(key)
	if !ok {
		t.Fatalf("%s isnt taken for a secret, the test shows nothing", key)
	}
	for _, kept := range []string{"data-" + key, "pvc-" + key, key + "-0", "shop_" + key, "x" + key, key + "ab"} {
		if got := h.Hide("claim " + kept + " bound"); got != "claim "+kept+" bound" {
			t.Errorf("Hide rewrote %q inside a longer name, %q", kept, got)
		}
	}
	for _, place := range []string{"%s", "key %s.", "acme.com/%s", "%s=x", `"%s"`, "data.%s.value", "(%s)"} {
		in := strings.ReplaceAll(place, "%s", key)
		if got := h.Hide(in); strings.Contains(got, key) || !strings.Contains(got, stand) {
			t.Errorf("Hide(%q) = %q, want the stand-in", in, got)
		}
	}
	md := "The key " + key + " is dropped.\n\n```sh\nkubectl apply -f restore/" + key + ".yaml\n```\n\nRun `cat restore/" + key + ".yaml` then see " + key + ".\n\n````\n```\n" + key + "\n````\n"
	got := h.HideMarkdown(md)
	want := "The key " + stand + " is dropped.\n\n```sh\nkubectl apply -f restore/" + key + ".yaml\n```\n\nRun `cat restore/" + key + ".yaml` then see " + stand + ".\n\n````\n```\n" + key + "\n````\n"
	if got != want {
		t.Errorf("HideMarkdown = %q, want %q", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
