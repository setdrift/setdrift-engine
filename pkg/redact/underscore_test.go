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
	{"prod_" + "github_pat_" + strings.Repeat("a1B2c3D4", 10), "a GitHub fine-grained token"},
	{"prod_" + "eyJ" + strings.Repeat("hbGc", 4) + ".eyJ" + strings.Repeat("zdWI", 4) + "." + strings.Repeat("Sf1K", 4), "a JSON web token"},
	{"prod_" + "glpat-" + strings.Repeat("a1B2c", 5), "a GitLab token"},
	{"prod_" + "AIza" + strings.Repeat("Sy1B2", 7), "a Google API key"},
	{"prod_" + "dckr_pat_" + strings.Repeat("a1B2c3", 5), "a Docker Hub token"},
	{"prod_" + "sk-ant-" + "api03-" + strings.Repeat("a1B2", 9), "an Anthropic API key"},
	{"prod_" + "sk-" + "proj-" + strings.Repeat("a1B2c", 9), "an OpenAI API key"},
	{"prod_" + "sntr" + "y_" + strings.Repeat("a1B2c", 9), "a Sentry token"},
	{"prod_" + "sq0" + "atp-" + strings.Repeat("a1B2c3", 5), "a Square token"},
	{"prod_" + "glc_" + strings.Repeat("a1B2", 9), "a Grafana token"},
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

// check a letter or digit before or after the token still isnt a boundary, so an ID inside a longer word isnt one
// an AWS access key is upper case and digits, so only those join it to a word, as the gatekeeper has it
func TestUnderscoreNotLetters(t *testing.T) {
	for _, v := range []string{"PROD" + awsKey, "9" + awsKey, awsKey + "PROD", awsKey + "9", "x" + "ghp_" + strings.Repeat("A1b2C3", 6)} {
		if got := redact.CredentialKind(v); got == "an AWS access key" || got == "a GitHub token" {
			t.Errorf("value %d: CredentialKind = %q, want no token shape", len(v), got)
		}
	}
}

// check a lower-case letter on either side of an AWS access key is a boundary, as the gatekeeper has it, so a value it would block is redacted
func TestAWSKeyAfterLowercase(t *testing.T) {
	for _, v := range []string{"prod" + awsKey, awsKey + "prod", "prod" + awsKey + "prod"} {
		if got := redact.CredentialKind(v); got != "an AWS access key" {
			t.Errorf("value %d: CredentialKind = %q, want an AWS access key", len(v), got)
		}
		out, _ := redact.Values(map[string]any{"note": v})
		if strings.Contains(out.(map[string]any)["note"].(string), awsKey) {
			t.Errorf("value %d: Values kept the key", len(v))
		}
	}
}

// check a token joined to text by _ in a value of many lines is found, one alone or two joined, and the value replaced whole
func TestUnderscoreSpan(t *testing.T) {
	other := "AKIA" + "Q3XK7ZP2M4WD9TRB"
	for _, c := range []struct{ v, want string }{
		{"prod_" + awsKey, "prod_" + redact.Placeholder},
		{awsKey + "_prod", redact.Placeholder + "_prod"},
		{awsKey + "_" + other + "_x", redact.Placeholder + "_" + redact.Placeholder + "_x"},
	} {
		out, _ := redact.Values(map[string]any{"note": "a: 1\nb: " + c.v + "\n"})
		if got := out.(map[string]any)["note"]; got != redact.Placeholder || !strings.Contains(c.want, redact.Placeholder) {
			t.Errorf("Values gave a value of %d characters, want it replaced whole", len(got.(string)))
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
