// tests that the gatekeeper's detector finds a URL whose userinfo holds a quote anywhere, as the collector does, keeps quoted lists and maps, and finds a URL right after a user's @

package contract

import (
	"fmt"
	"setdrift.io/setdrift-engine/internal/testguard"
	"strings"
	"testing"
	"time"
)

// quotedCases are the collector's, each password split at its @ so secret scanners dont flag this file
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
	{"a ' before an @ starting a password", "url: postgres://app:'@Z7mK2vL9" + "@db.acme.io/shop"},
	{"an escaped-slash URL after a quoted list's first", `x: ['redis:\u002f\u002fcache:6379','postgres:\u002f\u002fapp:Z7mK2"vL9` + `@db.acme.io']`},
	{"an entity-slash URL after a quoted list's first", `x: ['redis:&#47;&#47;cache:6379','postgres:&#47;&#47;app:Z7mK2"vL9` + `@db.acme.io']`},
	{"a URL right after a quoted list's host", "x: redis://u','v" + "@acme.io&postgres://app:Z7mK2\"vL9" + "@db.acme.io"},
	{"encoded whole, a ' at both edges", "url: https%3A%2F%2Fapp.acme.io%3A'Z7mK2vL9'" + "%40cache"},
}

// check that each URL hits
func TestDetectQuotedURL(t *testing.T) {
	for _, c := range quotedCases {
		if got := detect(c.in); got == "" {
			t.Errorf("%s: detect(%q) found nothing", c.name, c.in)
		}
	}
}

// check that quoted lists, maps and JSON fields holding a URL then an address, and a quoted reference, never hit
func TestDetectQuotedURLKept(t *testing.T) {
	for _, in := range []string{
		`{"url":"https://acme.io:8443","owner":"ops` + `@acme.io"}`,
		`{"url":"https://acme.io","owner":"ops` + `@acme.io"}`,
		`["https://acme.io:8443";"ops` + `@acme.io"]`,
		"['https://acme.io:8443','ops" + "@acme.io']",
		"x: `a://u:p`,`x" + "@y.acme.io`",
		"postgres://app:\"${PW}\"" + "@db.acme.io",
		"postgres://app:'$(cat /run/pw)'" + "@db.acme.io",
		"postgres://app:'" + marker + "'" + "@db.acme.io",
		"https://acme.io/o'brien" + "@acme.io",
		"see 'https://acme.io' or 'ops" + "@acme.io'",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
}

// check that a URL starting right after a user's @, its scheme one letter, is still found, the search goes on from the host's first character, not past it
func TestDetectURLAfterUserAt(t *testing.T) {
	for _, in := range []string{
		"a://deploy" + "@b://ghp_" + "Z7mK2AbCdEfGhIjKlMnOpQrStUvWxYz0123" + "@github.com",
		"git://deploy" + "@s3://Z7mK2AbCdEfGhIjKlMnOpQrStUvvL9XyZ012345" + "@bucket",
		"a://u" + "@b://u" + "@c://Z7mK2AbCdEfGhIjKlMnOpQrStUvvL9XyZ012345" + "@dev.azure.com",
		"a://deploy:${PW}" + "@b://app:Z7mK2vL9" + "@db.acme.io",
	} {
		if got := detect(in); got == "" {
			t.Errorf("detect(%q) found nothing", in)
		}
	}
}

// check that strings dense with quotes, colons and @ after one URL start are judged in linear time, by the work counted, invoking testguard.Linear, which no load on the machine changes
// 8 times the units does 8 times the work in linear time and 64 times in quadratic time, so a ratio over 12 fails
func TestDetectQuotedURLLinear(t *testing.T) {
	heavy(t)
	const small, large, maxRatio = 1_250, 10_000, 12.0
	// detecting gives back detecting on a string of n units
	detecting := func(unit string, n int) func() {
		v := "a://" + strings.Repeat(unit, n)
		return func() { detect(v) }
	}
	for _, unit := range []string{"'@", "',',", "\"@:", "'a://", "%27%40", "',%40", "x'\"`:", "u@a://"} {
		testguard.Linear(t, fmt.Sprintf("%d then %d of %q", small, large, unit), detecting(unit, small), detecting(unit, large), maxRatio, 512<<20, 10*time.Second)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
