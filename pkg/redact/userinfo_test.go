// tests that a credential in a URL's userinfo, a password of any length or a user thats itself a token, is redacted wherever a value holds it, and an account name or an @ in a path is kept

package redact

import (
	"strings"
	"testing"
)

// fake tokens, built here and never written whole in the source, so secret scanners dont flag this file
var (
	// uiAdoPAT has the shape of an Azure DevOps PAT, 52 lower-case base32 characters
	uiAdoPAT = "ujzdegxdncf32" + "epf3dhodzdoci" + "s2jhtlgmxgedn" + "73u55xtplpft7"
	// uiHexToken has the shape of a 40-character hex token
	uiHexToken = "fe228f219e" + "9cb0eb53f1" + "6947ccf25e" + "c84d8dbc74"
	// uiRandomToken has the shape of a random 32-character base62 token
	uiRandomToken = "4VucSmEH" + "gaKwVJ7f" + "aC9qEwjk" + "y40UVsWm"
	// uiBase64Pass is a password in base64 with a slash, a plus and an equals sign
	uiBase64Pass = "aB3/" + strings.Repeat("Kx9+", 5) + "Qw=="
	// uiGhToken has the shape of a GitHub token
	uiGhToken = "ghp_" + strings.Repeat("A1b2C3", 6)
	// uiGlToken has the shape of a GitLab token
	uiGlToken = "glpat-" + strings.Repeat("Xy7Z", 5)
)

// check that each URL with a credential in its userinfo is judged a secret, and that in a value of more than one line only the credential is replaced
func TestURLUserinfoCredentials(t *testing.T) {
	for _, c := range []struct{ name, in, leak string }{
		{"short password", "https://u:pw@git.acme.io/acme/shop", "pw@"},
		{"one-character password", "https://u:p@git.acme.io/acme/shop", ":p@"},
		{"short password oci", "oci://u:pw@registry.acme.io/charts", "pw@"},
		{"empty user", "redis://:pw@redis.acme.io:6379", "pw@"},
		{"azure devops pat as user", "https://" + uiAdoPAT + "@dev.azure.com/acme/shop/_git/shop", uiAdoPAT},
		{"hex token as user", "https://" + uiHexToken + "@bitbucket.org/acme/shop.git", uiHexToken},
		{"random token as user", "https://" + uiRandomToken + "@bitbucket.org/acme/shop.git", uiRandomToken},
		{"github token as user", "https://" + uiGhToken + "@github.com/acme/shop.git", uiGhToken},
		{"gitlab token as user", "https://" + uiGlToken + "@gitlab.com/acme/shop.git", uiGlToken},
		{"token user with x-oauth-basic", "https://" + uiRandomToken + ":x-oauth-basic@github.com/acme/shop.git", uiRandomToken},
		{"base64 password", "https://x-token-auth:" + uiBase64Pass + "@bitbucket.org/acme/shop.git", uiBase64Pass},
		{"password with a slash", "https://deploy:s3cret/pass@git.acme.io/acme/shop", "s3cret/pass"},
		{"oauth2 short token", "https://oauth2:abc@gitlab.com/acme/shop.git", "abc@"},
		{"scp form token user", uiAdoPAT + "@ssh.dev.azure.com:v3/acme/shop/shop", uiAdoPAT},
		{"scp form token user in text", "repo: " + uiHexToken + "@bitbucket.org:acme/shop.git", uiHexToken},
	} {
		t.Run(c.name, func(t *testing.T) {
			// invoking judge to check the value is a secret, its defined in assign.go
			if why := judge(c.in); why == "" {
				t.Fatalf("judge(%q) found nothing", c.in)
			}
			// invoking scrub on the value between two other lines, the credential goes and the lines around it stay
			out := scrub("name: shop\n" + c.in + "\ninterval: 5m")
			if strings.Contains(out, c.leak) {
				t.Errorf("credential survived: %q", out)
			}
			if !strings.Contains(out, Placeholder) || !strings.HasPrefix(out, "name: shop\n") || !strings.HasSuffix(out, "\ninterval: 5m") {
				t.Errorf("scrub = %q, want only the credential replaced", out)
			}
		})
	}
}

// check that the userinfo pattern keeps the host and path, so a multi-line value shows which repository it was
func TestURLUserinfoKeepsHost(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"https://u:pw@git.acme.io/acme/shop", "https://u:" + Placeholder + "@git.acme.io/acme/shop"},
		{"https://" + uiAdoPAT + "@dev.azure.com/acme/shop/_git/shop", "https://" + Placeholder + "@dev.azure.com/acme/shop/_git/shop"},
		{"https://" + uiRandomToken + ":x-oauth-basic@github.com/acme/shop.git", "https://" + Placeholder + ":" + Placeholder + "@github.com/acme/shop.git"},
		{uiAdoPAT + "@ssh.dev.azure.com:v3/acme/shop/shop", Placeholder + "@ssh.dev.azure.com:v3/acme/shop/shop"},
	} {
		out := scrub("a: b\n" + c.in)
		if want := "a: b\n" + c.want; out != want {
			t.Errorf("scrub(%q) = %q, want %q", c.in, out, want)
		}
	}
}

// check that an account name as a URL's user, an @ in a path and an email without a scheme are kept
func TestURLUserinfoKept(t *testing.T) {
	for _, in := range []string{
		"git@github.com:acme/shop.git",
		"ssh://git@github.com/acme/shop.git",
		"ssh://git@ssh.dev.azure.com/v3/acme/shop/shop",
		"https://oauth2@gitlab.com/acme/shop.git",
		"https://x-access-token@github.com/acme/shop.git",
		"https://x-token-auth@bitbucket.org/acme/shop.git",
		"https://AWS@123456789012.dkr.ecr.us-east-1.amazonaws.com",
		"https://_json_key@us-docker.pkg.dev/acme/charts",
		"https://deploy@git.acme.io/acme/shop.git",
		"https://deploy-bot-production@git.acme.io/acme/shop.git",
		"https://ServiceAccountForCiCd@git.acme.io/acme/shop.git",
		"https://registry.npmjs.org/%40acme/shop",
		"https://registry.npmjs.org/@acme/shop",
		"oci://ghcr.io/acme/shop@sha256:" + strings.Repeat("ab12", 16),
		"oci://registry.acme.io:5000/charts/shop@sha256:" + strings.Repeat("ab12", 16),
		"https://github.com/acme/shop.git@v1.2.3",
		"https://git.acme.io:8443/acme/shop.git@v1.2.3",
		"git+https://github.com/acme/shop.git@v1.2.3",
		"https://git.acme.io/shop.git?token=${GIT_TOKEN}",
		"https://oauth2:${GIT_TOKEN}@gitlab.com/acme/shop.git",
		"ghcr.io/acme/shop@sha256:" + strings.Repeat("ab12", 16),
		"owner: platform-team@acme.io",
		"contact platform.oncall.engineering@acme.io: weekdays",
		`{"url":"https://acme.io","owner":"x@acme.io"}`,
		"http://[::1]:8080/a@b",
	} {
		// invoking matchValue to check no pattern finds a credential, its defined in patterns.go
		if why := matchValue(in); why != "" {
			t.Errorf("matchValue(%q) = %q, want nothing", in, why)
		}
	}
}

// check tokenUser on each side of its rule
func TestTokenUser(t *testing.T) {
	for _, c := range []struct {
		user string
		want bool
	}{
		{uiAdoPAT, true},
		{uiHexToken, true},
		{uiRandomToken, true},
		{uiGhToken, true},
		{uiGlToken, true},
		{"git", false},
		{"oauth2", false},
		{"x-access-token", false},
		{"x-token-auth", false},
		{"AWS", false},
		{"_json_key", false},
		{"deploy", false},
		{"deploy-bot-production", false},
		{"svc-shop-ci-2024-prod", false},
		{"ServiceAccountForCiCd", false},
		{"alice%40acme.io", false},
		{"${GIT_USER}", false},
		{Placeholder, false},
	} {
		if got := tokenUser(c.user); got != c.want {
			t.Errorf("tokenUser(%q) = %v, want %v", c.user, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
