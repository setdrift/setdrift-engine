// tests the corpus loads, and the ratchet that keeps a pull request from doing worse than main on it

package secretbar

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dir is the corpus, from this package
const dir = "../../testdata/corpus/secret-bar"

// check that every case file loads and every case builds, the measuring test checks each value is in its object
func TestLoad(t *testing.T) {
	cases, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string][2]int{}
	for _, c := range cases {
		n := by[c.Source]
		if c.Secret {
			n[0]++
		} else {
			n[1]++
		}
		by[c.Source] = n
	}
	t.Logf("%d cases, secrets and not by source %v", len(cases), by)
}

// check that the cases the v0.7.1 bar names are in the corpus, so none can be dropped unseen
func TestNamedCases(t *testing.T) {
	cases, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	secret := map[string]bool{}
	for _, c := range cases {
		secret[c.ID] = c.Secret
	}
	want := map[string]bool{"pr548-mozilla-ca-bundle": false, "named-ca-locator-microsoft": false, "named-ca-locator-digicert-g2": false, "named-ca-locator-digicert-g2-issuing": false}
	for _, id := range []string{"cert-time", "cert-serial", "cert-ext-integer", "cert-ext-unparsed", "pgp-subpacket"} {
		want["pr548-crafted-"+id] = true
	}
	for _, f := range []string{"azure-sas", "servicebus", "aws-asia", "aws-session", "gcp-ya29", "gcp-refresh", "gocspx", "dockerconfig", "eks-token", "aws-presigned"} {
		for _, where := range []string{"env", "configmap", "errtext"} {
			want["cloud-"+f+"-"+where] = true
		}
	}
	for id, is := range want {
		if got, ok := secret[id]; !ok || got != is {
			t.Errorf("case %s: there %v, secret %v, want secret %v", id, ok, got, is)
		}
	}
}

// check that a case file's file field reads a kept value from beside it, and is refused for a secret, a path or a case with text too
func TestLoadFile(t *testing.T) {
	for name, c := range map[string]struct {
		fields string
		ok     bool
	}{
		"kept":      {"secret: false\n  file: ca.pem", true},
		"secret":    {"secret: true\n  file: ca.pem\n  values: [\"{A8}\"]", false},
		"a path":    {"secret: false\n  file: ../ca.pem", false},
		"with text": {"secret: false\n  file: ca.pem\n  text: shop", false},
		"missing":   {"secret: false\n  file: gone.pem", false},
	} {
		d := t.TempDir()
		y := "source: s\nlicense: l\ncases:\n- id: a\n  where: configmap\n  name: ca.crt\n  from: f\n  " + c.fields + "\n"
		for f, b := range map[string]string{"a.yaml": y, "ca.pem": "public"} {
			if err := os.WriteFile(filepath.Join(d, f), []byte(b), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		got, err := Load(d)
		if (err == nil) != c.ok || c.ok && got[0].Text != "public" {
			t.Errorf("%s: loaded %v, want %v", name, err == nil, c.ok)
		}
	}
}

// check that the corpus results of this tree do no worse than main's on any case main had, when SECRETBAR_MAIN names main's baseline.json
// CI gives it from the pull request's base, a pull request may only add cases or do better
func TestRatchet(t *testing.T) {
	base := os.Getenv("SECRETBAR_MAIN")
	if base == "" {
		t.Skip("SECRETBAR_MAIN not set, CI sets it to main's testdata/corpus/secret-bar/baseline.json")
	}
	if _, err := os.Stat(base); err != nil {
		t.Skipf("main has no baseline yet: %v", err)
	}
	b, err := Read(base)
	if err != nil {
		t.Fatal(err)
	}
	h, err := Read(dir + "/baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	ch := Compare(b, h)
	for _, w := range ch.Worse {
		t.Errorf("worse than main: %s", w)
	}
	for _, id := range ch.Removed {
		t.Errorf("case %s is on main and not here, a case is never taken out", id)
	}
	t.Logf("%d cases added, %d results better than main", len(ch.Added), len(ch.Better))
}

// check that Compare finds a case gone worse, and takes a new case or a better one as no regression
func TestCompare(t *testing.T) {
	base := &Results{Cases: []string{"a", "b", "c"}, Paths: map[string]*Path{"export": {Missed: []string{"a"}, Flagged: []string{}}}}
	head := &Results{Cases: []string{"a", "b", "c", "d"}, Paths: map[string]*Path{"export": {Missed: []string{"b", "d"}, Flagged: []string{"c"}}}}
	ch := Compare(base, head)
	if strings.Join(ch.Worse, ",") != "export misses b,export flags c" || strings.Join(ch.Better, ",") != "export no longer misses a" || strings.Join(ch.Added, ",") != "d" {
		t.Errorf("got %+v", ch)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
