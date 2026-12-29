// tests that a token joined to other text by an _ is still found, on either side, when the token's own characters cant hold an _

package redact_test

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// gluedTokens are values that hold a token joined by an _, each built from parts so no file holds one whole, and the kind each is
var gluedTokens = []struct{ v, want string }{
	{"prod_" + awsKey, "an AWS access key"},
	{awsKey + "_prod", "an AWS access key"},
	{"x_" + "ghp_" + strings.Repeat("A1b2C3", 6), "a GitHub token"},
	{"ghp_" + strings.Repeat("A1b2C3", 6) + "_x", "a GitHub token"},
	{"shop_" + "npm_" + strings.Repeat("a1B2c3", 6), "an npm token"},
	{"shop_" + "LTAI" + strings.Repeat("a1B2", 5) + "_v2", "an Alibaba Cloud access key"},
}

// check each value is found as its kind, kept out of an export and given as a hit by a scan
func TestGluedByUnderscore(t *testing.T) {
	for _, c := range gluedTokens {
		if got := redact.CredentialKind(c.v); got != c.want {
			t.Errorf("value %d: CredentialKind = %q, want %q", len(c.v), got, c.want)
		}
		doc := map[string]any{"note": c.v}
		out, paths := redact.Values(doc)
		if strings.Contains(out.(map[string]any)["note"].(string), c.v) || len(paths) != 1 {
			t.Errorf("value for %q: Values kept it, paths %v", c.want, paths)
		}
		if hits := redact.ScanValues(map[string]any{"note": c.v}); len(hits) == 0 {
			t.Errorf("value for %q: ScanValues found nothing", c.want)
		}
	}
}

// check a run of letters and digits before or after the token still isnt a boundary, so an ID inside a longer word isnt one
func TestUnderscoreNotLetters(t *testing.T) {
	for _, v := range []string{"prod" + awsKey, awsKey + "prod", "x" + "ghp_" + strings.Repeat("A1b2C3", 6)} {
		if got := redact.CredentialKind(v); got == "an AWS access key" || got == "a GitHub token" {
			t.Errorf("value %d: CredentialKind = %q, want no token shape", len(v), got)
		}
	}
}

// check only the token is replaced in a value of many lines, the text joined to it kept, and two tokens joined by one _ are both replaced
func TestUnderscoreSpan(t *testing.T) {
	other := "AKIA" + "Q3XK7ZP2M4WD9TRB"
	for _, c := range []struct{ v, want string }{
		{"prod_" + awsKey, "prod_" + redact.Placeholder},
		{awsKey + "_prod", redact.Placeholder + "_prod"},
		{awsKey + "_" + other + "_x", redact.Placeholder + "_" + redact.Placeholder + "_x"},
	} {
		out, _ := redact.Values(map[string]any{"note": "a: 1\nb: " + c.v + "\n"})
		if got := out.(map[string]any)["note"]; got != "a: 1\nb: "+c.want+"\n" {
			t.Errorf("Values gave a value of %d characters, want the line b: %s", len(got.(string)), c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
