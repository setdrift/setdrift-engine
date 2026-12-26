// tests that a credential in a URL's userinfo, a password of any length or a user thats itself a token, is redacted wherever a value holds it, and an account name or an @ in a path is kept

package redact

import (
	"math/rand/v2"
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
	// uiLowPAT is an Azure DevOps PAT shape whose runs camelParts reads as words
	uiLowPAT = "pxi43ymhgj3v7" + "uouktolilrve6" + "2fnnmomayaqfj" + "owndyvwipjxx6"
	// uiBase64URL is a base64url token with dashes and underscores all through it
	uiBase64URL = "Kq3-xT9_bN2w" + "-Lm7_Rz4-Ha8" + "_Pv5-Yc1_Ue6" + "-Df0_Gs"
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
		{"@ in a short password", "https://u:p@ss@git.acme.io/acme/shop", "ss@git"},
		{"@ in a long password", "https://u:p@ssw0rdlong@git.acme.io", "ssw0rdlong"},
		{"escaped slashes in JSON", `{"repo":"https:\/\/u:pw@git.acme.io\/acme"}`, "pw@"},
		{"escaped slashes token user", `{"repo":"https:\/\/` + uiHexToken + `@bitbucket.org\/acme\/shop.git"}`, uiHexToken},
		{"scp form in angle brackets", "repo=<" + uiAdoPAT + "@ssh.dev.azure.com:v3/acme/shop/shop>", uiAdoPAT},
		{"scp form after a semicolon", "x;" + uiHexToken + "@bitbucket.org:acme/shop.git", uiHexToken},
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
		{"https://u:pw@h.acme.io/x@v1", "https://u:" + Placeholder + "@h.acme.io/x@v1"},
		{"https://u:p@ss@git.acme.io/acme/shop", "https://u:" + Placeholder + "@git.acme.io/acme/shop"},
		{"https://u:p@ssw0rdlong@git.acme.io", "https://u:" + Placeholder + "@git.acme.io"},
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
		`{"repo":"https:\/\/git.acme.io:8443\/acme\/shop.git@v1.2.3"}`,
		"https://git.acme.io/acme/shop?x=a@b",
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
		{uiLowPAT, true},
		{uiBase64URL, true},
		{"Shop_Deployer_2024_Prod_EUWest1_ReadOnly", false},
		{"Acme-Shop-Deployer-Prod-EU-West1-2024-v2", false},
		{"terraformcloudagentprod2024", false},
		{"kubernetes123deployer456", false},
		{"alice%40acme.io", false},
		{"${GIT_USER}", false},
		{Placeholder, false},
	} {
		if got := tokenUser(c.user); got != c.want {
			t.Errorf("tokenUser(%q) = %v, want %v", c.user, got, c.want)
		}
	}
}

// randomUsers makes n random users of length size from the alphabet, by a fixed seed so a run can be repeated
func randomUsers(n, size int, alphabet string) []string {
	r := rand.New(rand.NewPCG(1, 2))
	out := make([]string, n)
	// making each user
	for i := range out {
		b := make([]byte, size)
		for j := range b {
			b[j] = alphabet[r.IntN(len(alphabet))]
		}
		out[i] = string(b)
	}
	return out
}

// check that tokenUser takes every one of 5000 random Azure DevOps PAT shapes, 52 lower-case base32 characters
func TestTokenUserBase32(t *testing.T) {
	missed := 0
	// going through the samples, counting the ones taken for a name
	for _, u := range randomUsers(5000, 52, "abcdefghijklmnopqrstuvwxyz234567") {
		if !tokenUser(u) {
			missed++
		}
	}
	if missed > 0 {
		t.Errorf("tokenUser missed %d of 5000 base32 PATs", missed)
	}
}

// check how many of 5000 random 43-character base64url tokens tokenUser takes, a run without a digit or of low entropy can be missed
func TestTokenUserBase64URL(t *testing.T) {
	missed := 0
	// going through the samples, counting the ones taken for a name
	for _, u := range randomUsers(5000, 43, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_") {
		if !tokenUser(u) {
			missed++
		}
	}
	t.Logf("base64url: %d of 5000 missed (%.2f%%)", missed, float64(missed)/50)
	if missed > maxBase64URLMisses {
		t.Errorf("tokenUser missed %d of 5000 base64url tokens, want at most %d", missed, maxBase64URLMisses)
	}
}

// maxBase64URLMisses is the most of TestTokenUserBase64URL's samples that can be missed, 49 are, a token whose longest run between dashes is 16 or more and of low entropy
const maxBase64URLMisses = 75

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
