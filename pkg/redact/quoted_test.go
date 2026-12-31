// tests that a URL whose userinfo holds a quote anywhere, a shell's splice, a " or backtick, a ' by punctuation or at both edges, or one encoded whole, is redacted whole, and that quoted lists and maps are kept

package redact

import (
	"fmt"
	"setdrift.io/setdrift-engine/internal/testguard"
	"strings"
	"testing"
	"time"
)

// quotedCases are URLs only quotedURLPattern finds, each password split at its @ so secret scanners dont flag this file, the gatekeeper's and the parity tests have the same
var quotedCases = []struct{ name, in string }{
	{"a shell splice", "psql 'postgres://app:Z7mK2'\"'\"'vL9" + "@db.acme.io/shop'"},
	{"a shell splice starting a password", "psql 'postgres://app:'\"'\"'Z7mK2vL9" + "@db.acme.io/shop'"},
	{"a shell splice ending a password", "psql 'postgres://app:Z7mK2vL9'\"'\"'" + "@db.acme.io/shop'"},
	{"a shell splice in the user", "psql 'postgres://o'\"'\"'brien:Z7mK2vL9" + "@db.acme.io/shop'"},
	{"a double quote splice", "psql \"postgres://app:Z7mK2\"'\"'\"vL9" + "@db.acme.io/shop\""},
	{"an escaped double quote", "psql \"postgres://app:Z7mK2\\\"vL9" + "@db.acme.io/shop\""},
	{"a double quote in a password", "url: postgres://app:Z7mK2\"vL9" + "@db.acme.io/shop"},
	{"a double quote starting a password", "url: postgres://app:\"Z7mK2vL9" + "@db.acme.io/shop"},
	{"a double quote ending a password", "url: postgres://app:Z7mK2vL9\"" + "@db.acme.io/shop"},
	{"a backtick in a password", "url: postgres://app:Z7mK2`vL9" + "@db.acme.io/shop"},
	{"a backtick ending a password", "url: postgres://app:Z7mK2vL9`" + "@db.acme.io/shop"},
	{"a ' at both edges", "url: postgres://app:'Z7mK2vL9'" + "@db.acme.io/shop"},
	{"a ' at both edges, quoted", "url: 'postgres://app:'Z7mK2vL9'" + "@db.acme.io/shop'"},
	{"YAML single quotes, a doubled ' at both edges", "url: 'postgres://app:''Z7mK2vL9''" + "@db.acme.io/shop'"},
	{"YAML single quotes, four doubled '", "url: 'postgres://app:Z7mK2''''''''vL9" + "@db.acme.io/shop'"},
	{"seven ' in a row", "url: postgres://app:Z7mK2'''''''vL9" + "@db.acme.io/shop"},
	{"a ' before a comma", "url: postgres://app:Z7mK2',vL9" + "@db.acme.io/shop"},
	{"a ' after a comma", "url: postgres://app:Z7mK2,'vL9" + "@db.acme.io/shop"},
	{"a ' before a semicolon", "url: postgres://app:Z7mK2';vL9" + "@db.acme.io/shop"},
	{"a ' before a colon", "url: postgres://app:Z7mK2':vL9" + "@db.acme.io/shop"},
	{"a ' before an equals sign", "url: postgres://app:Z7mK2'=vL9" + "@db.acme.io/shop"},
	{"a ' before an &", "url: postgres://app:Z7mK2'&vL9" + "@db.acme.io/shop"},
	{"a ' before a parenthesis", "url: postgres://app:Z7mK2'(vL9" + "@db.acme.io/shop"},
	{"a ' before a |", "url: postgres://app:Z7mK2'|vL9" + "@db.acme.io/shop"},
	{"a ' before a +", "url: postgres://app:Z7mK2'+vL9" + "@db.acme.io/shop"},
	{"a ' before a bracket", "url: postgres://app:Z7mK2'[vL9" + "@db.acme.io/shop"},
	{"a ' by a comma in the user", "url: postgres://o,'brien:Z7mK2vL9" + "@db.acme.io"},
	{"a ' by a parenthesis in the user", "url: postgres://o'(brien:Z7mK2vL9" + "@db.acme.io"},
	{"a ' in a token user", "url: https://Z7mK2AbCdEfGhIjKlMnOpQrStUv'vL9XyZ012345" + "@dev.azure.com/acme"},
	{"a ' starting a token user", "url: https://'Z7mK2AbCdEfGhIjKlMnOpQrStUvvL9XyZ012345" + "@dev.azure.com/acme"},
	{"userinfo encoded, a ' by a comma", "url: postgres://app%3AZ7mK2',vL9" + "@db.acme.io"},
	{"encoded whole, a ' by a comma", "url: postgres%3A%2F%2Fapp%3AZ7mK2',vL9" + "%40db.acme.io"},
	{"encoded whole, a ' by a %2C", "url: postgres%3A%2F%2Fapp%3AZ7mK2'%2CvL9" + "%40db.acme.io"},
	{"encoded whole, a %27 by a %2C", "url: postgres%3A%2F%2Fapp%3AZ7mK2%27%2CvL9" + "%40db.acme.io"},
	{"an escaped-slash URL after a quoted list's first", `x: ['redis:\u002f\u002fcache:6379','postgres:\u002f\u002fapp:Z7mK2"vL9` + `@db.acme.io']`},
	{"an entity-slash URL after a quoted list's first", `x: ['redis:&#47;&#47;cache:6379','postgres:&#47;&#47;app:Z7mK2"vL9` + `@db.acme.io']`},
	{"a URL right after a quoted list's host", "x: redis://u','v" + "@acme.io&postgres://app:Z7mK2\"vL9" + "@db.acme.io"},
	{"encoded whole, a ' at both edges", "url: https%3A%2F%2Fapp.acme.io%3A'Z7mK2vL9'" + "%40cache"},
}

// check that each URL is judged a secret, its whole URL replaced, no part of the password left, no host after the placeholder, and a second scrub changes nothing
func TestQuotedURL(t *testing.T) {
	for _, c := range quotedCases {
		t.Run(c.name, func(t *testing.T) {
			if why := judge(c.in); why == "" {
				t.Fatalf("judge(%q) found nothing", c.in)
			}
			in := "name: shop\n" + c.in + "\ninterval: 5m"
			out := scrub(in)
			if strings.Contains(out, "vL9") || strings.Contains(out, "Z7mK2") {
				t.Errorf("credential survived: %q", out)
			}
			if out != Placeholder {
				t.Errorf("scrub = %q, want the value replaced whole", out)
			}
			if strings.Contains(out, Placeholder+"@") || strings.Contains(out, Placeholder+"%40") {
				t.Errorf("scrub = %q, a host follows the placeholder", out)
			}
			if judge(out) != "" {
				t.Errorf("scrub = %q, still judged a secret, a second scrub would change it", out)
			}
		})
	}
}

// check that quoted lists, maps and JSON fields holding a URL then an address, and a quoted reference, are kept
func TestQuotedURLKept(t *testing.T) {
	for _, in := range []string{
		`{"url":"https://acme.io:8443","owner":"ops` + `@acme.io"}`,
		`{"url":"https://acme.io","owner":"ops` + `@acme.io"}`,
		`["https://acme.io:8443";"ops` + `@acme.io"]`,
		"['https://acme.io:8443','ops" + "@acme.io']",
		"x: `a://u:p`,`x" + "@y.acme.io`",
		"postgres://app:\"${PW}\"" + "@db.acme.io",
		"postgres://app:'$(cat /run/pw)'" + "@db.acme.io",
		"postgres://app:'" + Placeholder + "'" + "@db.acme.io",
		"https://acme.io/o'brien" + "@acme.io",
		"see 'https://acme.io' or 'ops" + "@acme.io'",
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

// check that values dense with quotes, colons and @ after one URL start are judged in linear time, by the work counted, invoking testguard.Linear, which no load on the machine changes
// 8 times the units does 8 times the work in linear time and 64 times in quadratic time, so a ratio over 12 fails
func TestQuotedURLLinear(t *testing.T) {
	heavy(t)
	const small, large, maxRatio = 1_250, 10_000, 12.0
	// judge gives back judging a value of n units
	judge := func(unit string, n int) func() {
		v := "a://" + strings.Repeat(unit, n)
		return func() { CredentialKind(v) }
	}
	for _, unit := range []string{"'@", "',',", "\"@:", "'a://", "%27%40", "',%40", "x'\"`:"} {
		testguard.Linear(t, fmt.Sprintf("%d then %d of %q", small, large, unit), judge(unit, small), judge(unit, large), maxRatio, 512<<20, 10*time.Second)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
