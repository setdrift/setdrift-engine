// tests that a credential in a URL's userinfo, a password of any length or a user thats itself a token, is redacted wherever a value holds it, and an account name or an @ in a path is kept

package redact

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/testnames"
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
	// uiBase36Token has the shape of a random 32-character token of lower-case letters and digits
	uiBase36Token = "q7m2x9kd" + "4tz8w1pr" + "6vb3nj0c" + "5yh8fs2g"
	// uiBase36Short is the same shape at 20 characters, the shortest judged
	uiBase36Short = "zx9q3kd8m2" + "p7r4t6w1y5"
	// uiBase36Word is a random lower-case token with a word inside it
	uiBase36Word = "k3x9shopq2m7" + "v4p8z5r1t6w0"
)

// check that a bare variable as a URL's password is judged a value, and a password with no host after its @ is found, a complete ${...} or $(...) reference isnt
func TestURLPasswordBareVariableNoHost(t *testing.T) {
	for _, in := range []string{
		"z://u:$PW@cache.acme.internal:6379",
		"redis://:$PW@cache",
		"a://:pw@",
		"a://:p@ x",
		"a://:p@/x",
	} {
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
	}
	for _, in := range []string{"redis://:${PW}@cache", "redis://:$(PW)@cache", "redis://:${PW}@"} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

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
		{"double-escaped slashes", `{\"repo\":\"https:\\/\\/u:pw@git.acme.io\\/acme\"}`, "pw@"},
		{"double-escaped slashes, the slash escaped too", `{\"repo\":\"https:\\\/\\\/u:pw@git.acme.io\\\/acme\"}`, "pw@"},
		{"double-escaped slashes token user", `{\"repo\":\"https:\\/\\/` + uiAdoPAT + `@dev.azure.com\\/acme\\/shop\"}`, uiAdoPAT},
		{"double-escaped slashes token user and password", `https:\\/\\/` + uiRandomToken + `:x-oauth-basic@github.com\\/acme`, uiRandomToken},
		{"slashes escaped once then twice", `https:\/\\/u:pw@git.acme.io\/acme`, "pw@"},
		{"slashes escaped three times then once", `https:\\\/\/u:pw@git.acme.io\/acme`, "pw@"},
		{"second slash escaped only", `https:/\/u:pw@git.acme.io/acme`, "pw@"},
		{"slashes after 4 backslashes", `https:\\\\/\\\\/u:pw@git.acme.io\\\\/acme`, "pw@"},
		{"slashes after 7 backslashes", `https:\\\\\\\/\\\\\\\/u:pw@git.acme.io\\\\\\\/acme`, "pw@"},
		{"token user after 7 backslashes", `https:\\\\\\\/\\\\\\\/` + uiHexToken + `@bitbucket.org\\\\\\\/acme`, uiHexToken},
		{"token user with mixed escapes", `https:\/\\/` + uiAdoPAT + `@dev.azure.com\/acme`, uiAdoPAT},
		{"lower-case token as user", "https://" + uiBase36Token + "@git.acme.io/acme/shop.git", uiBase36Token},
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
		{`https:\\/\\/u:pw@git.acme.io\\/acme`, `https:\\/\\/u:` + Placeholder + `@git.acme.io\\/acme`},
		{`https:\\/\\/` + uiAdoPAT + `@dev.azure.com\\/acme`, `https:\\/\\/` + Placeholder + `@dev.azure.com\\/acme`},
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
		`{\"repo\":\"https:\\/\\/git.acme.io:8443\\/acme\\/shop.git@v1.2.3\"}`,
		`{\"repo\":\"https:\\/\\/deploy@git.acme.io\\/acme\\/shop.git\"}`,
		`https:\\\\\\\/\\\\\\\/git.acme.io:8443\\\\\\\/acme\\\\\\\/shop.git@v1.2.3`,
		"https://svcacctk8sprdusw2shop@git.acme.io/acme/shop.git",
		"svcacctk8sprdusw2shop@git.acme.io:acme/shop.git",
		"https://git.acme.io/acme/shop?x=a@b",
		"abfss://shopdata2024archive7x" + "@acmeshop.dfs.core.windows.net/raw/orders",
		"wasbs://k3x9q2m7v4p8shopraw01" + "@acmeshop.blob.core.windows.net/raw",
		"abfs://" + uiRandomToken + "@acmeshop.dfs.core.windows.net/raw",
		"wasb://" + uiHexToken + "@acmeshop.blob.core.windows.net/raw",
	} {
		// invoking matchValue to check no pattern finds a credential, its defined in patterns.go
		if why := matchValue(in); why != "" {
			t.Errorf("matchValue(%q) = %q, want nothing", in, why)
		}
	}
}

// encodedSlashes are the slashes after a scheme encoded each way a URL can hold them, as one URL inside another URL's query, a JSON string or HTML writes them
var encodedSlashes = []string{`%2F`, `%2f`, `\u002f`, `\u002F`, `\\u002f`, `\x2f`, `\x2F`, `&#x2F;`, `&#x2f;`, `&#47;`}

// check that a URL whose slashes are encoded is judged as a plain one, a password or a token as its user is a secret, an account name, an @ in a path or a port before a path isnt
func TestURLUserinfoEncodedSlashes(t *testing.T) {
	for _, sl := range encodedSlashes {
		for _, c := range []struct{ name, in, leak string }{
			{"password", "https:" + sl + sl + "u:pw@git.acme.io" + sl + "acme", "pw@"},
			{"token as user", "https:" + sl + sl + uiAdoPAT + "@dev.azure.com" + sl + "acme" + sl + "shop", uiAdoPAT},
		} {
			// invoking judge and scrub, theyre defined in assign.go and scrub.go
			if why := judge(c.in); why == "" {
				t.Errorf("%s with %s: judge(%q) found nothing", c.name, sl, c.in)
			}
			if out := scrub("name: shop\n" + c.in); strings.Contains(out, c.leak) || !strings.Contains(out, Placeholder) {
				t.Errorf("%s with %s: credential survived: %q", c.name, sl, out)
			}
		}
		for _, in := range []string{
			"https:" + sl + sl + "git.acme.io" + sl + "acme" + sl + "shop.git",
			"https:" + sl + sl + "deploy@git.acme.io" + sl + "acme" + sl + "shop.git",
			"https:" + sl + sl + "git.acme.io" + sl + "acme" + sl + "shop.git@v1.2.3",
			"https:" + sl + sl + "git.acme.io:8443" + sl + "acme" + sl + "shop.git@v1.2.3",
			"https:" + sl + sl + "oauth2:${GIT_TOKEN}@gitlab.com" + sl + "acme",
		} {
			// invoking matchValue, its defined in patterns.go
			if why := matchValue(in); why != "" {
				t.Errorf("matchValue(%q) = %q, want nothing", in, why)
			}
		}
	}
}

// pastHost are URLs with encoded slashes whose plain form holds no credential, a user would run past the host to the next colon, so each is kept
// a redirect URL in a query, an image with a digest, the same in a JSON string, and a token-shaped host with a port before a path
var pastHost = []string{
	"redirect_uri=https:%2F%2Fapp.acme.io%2Fcb&state=a:b@c",
	"https:%2F%2Fghcr.io%2Facme%2Fshop:v1.2.3@sha256:0123abcd",
	"https:%2F%2Fdocker.io%2Flibrary%2Facme-shop:1.4@sha256:" + strings.Repeat("0123abcd", 8),
	`{"u":"https:\u002f\u002fghcr.io\u002facme\u002fshop:v1@sha256:0123"}`,
	"https:&#x2F;&#x2F;" + uiAdoPAT + ":8443&#x2F;acme@git.acme.io&#x2F;acme",
	"https:%2F%2F%2Fghcr.io%2Facme%2Fshop:v1.2.3@sha256:0123abcd",
}

// pastHostSecrets are credentials near those shapes, a URL inside one passed over, a slash in userinfo encoded one level deeper or escaped once more than the scheme's,
// a URL after a port before a path whose match ran into it, and a scheme with more than two slashes
var pastHostSecrets = []struct{ in, leak string }{
	{"https:%2F%2Fadmin:s3cret@db.acme.internal", "s3cret"},
	{"https:%2F%2Fa.io%2Fcb&next=https:%2F%2Fu:s3cretpw@git.acme.io", "s3cretpw"},
	{"https:%2F%2Fdeploy:s3cret%252Fpass@git.acme.io%2Facme", "s3cret%252Fpass"},
	{"https:%2F%2Fu%252Fx:s3cretpw@git.acme.io%2Facme", "s3cretpw"},
	{`https:\\u002f\\u002fu\u002fx:s3cretpw@git.acme.io`, "s3cretpw"},
	{"https:%2F%2F" + uiAdoPAT + "@dev.azure.com%2Facme&next=https:%2F%2Fghcr.io%2Facme:v1@x", uiAdoPAT},
	{"redirect_uri=https:%2F%2Fapp.acme.io%2Fcb&state=a:b@c&x=https:%2F%2Fgit.acme.io:8443%2Facme%2Fshop.git@v1.2.3&next=redis:%2F%2Fsvc-acme:s3cret@db.acme.internal", "s3cret"},
	{"https://git.acme.io:8443/acme/shop.git@v1.2.3,redis://svc-acme:s3cret@db.acme.internal", "s3cret"},
	{"https:%2F%2Fgit.acme.io:8443%2Facme%2Fshop.git@v1.2.3;amqp:&#x2F;&#x2F;deploy:s3cret@db.acme.internal", "s3cret"},
	{"https:%2F%2F%2Fadmin:s3cret@db.acme.internal", "s3cret"},
	{"https:%2F%2F%2F%2Fadmin:s3cret@db.acme.internal", "s3cret"},
	{"https:///admin:s3cret@db.acme.internal", "s3cret"},
}

// check that a match whose user holds the scheme's own encoded slash is passed over, and that a credential after it or with a slash of another form is still found
func TestURLUserinfoPastHost(t *testing.T) {
	for _, in := range pastHost {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(in); why != "" {
			t.Errorf("matchValue(%q) = %q, want nothing", in, why)
		}
		if out := scrub("name: shop\n" + in); out != "name: shop\n"+in {
			t.Errorf("scrub of %q = %q, want it kept", in, out)
		}
	}
	for _, c := range pastHostSecrets {
		// invoking judge, its defined in assign.go
		if why := judge(c.in); why == "" {
			t.Errorf("judge(%q) found nothing", c.in)
		}
		if out := scrub("name: shop\n" + c.in); strings.Contains(out, c.leak) || !strings.Contains(out, Placeholder) {
			t.Errorf("credential survived: %q", out)
		}
	}
}

// check that after maxPassedOver matches passed over the rest are judged as they are, and so is one longer than maxPassedLen, as the gatekeeper does
func TestURLUserinfoPassedOverBound(t *testing.T) {
	for _, in := range []string{
		strings.Repeat("https:%2F%2Fa.io%2Fcb&x=", maxPassedOver+1) + "a:b@c",
		"https:%2F%2Fa.io%2F" + strings.Repeat("x", maxPassedLen) + ":b@c",
	} {
		if why := matchValue(in); why == "" {
			t.Errorf("matchValue of %d bytes found nothing", len(in))
		}
	}
	if why := matchValue(strings.Repeat("https:%2F%2Fa.io%2Fcb&x=", maxPassedOver-1) + "a:b@c"); why != "" {
		t.Errorf("matchValue after %d passed over = %q, want nothing", maxPassedOver-1, why)
	}
}

// check sameSlash on each side of its rule
func TestSameSlash(t *testing.T) {
	for _, c := range []struct {
		form, s string
		want    bool
	}{
		{"%2F", "app.acme.io%2fcb", true},
		{"%2f", "a%252Fb", false},
		{`\u002f`, `ghcr.io\u002Facme`, true},
		{`\u002f`, `u\\u002fx`, false},
		{`\\u002f`, `u\\u002fx`, true},
		{`\\u002f`, `u\u002fx`, false},
		{"&#x2F;", "8443&#x2f;acme", true},
		{"&#x2F;", "8443&#47;acme", false},
		{`\/`, "anything", false},
		{"/", "anything", false},
	} {
		if got := sameSlash(c.form, c.s); got != c.want {
			t.Errorf("sameSlash(%q, %q) = %v, want %v", c.form, c.s, got, c.want)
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
		{uiLowPAT, true},
		{uiBase64URL, true},
		{uiBase36Token, true},
		{uiBase36Short, true},
		{uiBase36Word, true},
		{"svcacctk8sprdusw2shopapi." + "k9x2m4q8z1w7p3r5", true},
		{"svcacctk8sprdusw2shopapi." + "k9x2m4q8z1w7p3", true},
		{"svcacctk8sprdusw2shopapi." + "Kx9mQ2vR7tLp", true},
		{"svcacctk8sprdusw2shopapi.prod-usw2", false},
		{"svcacctk8sprdusw2shopapi.postgresql2024", false},
		{"svcacctk8sprdusw2shop" + "q7m2x9kd", true},
		{"alice%40acme.io", false},
		{"${GIT_USER}", false},
		{Placeholder, false},
	} {
		if got := tokenUser(c.user); got != c.want {
			t.Errorf("tokenUser(%q) = %v, want %v", c.user, got, c.want)
		}
	}
	// going through the names the gatekeeper's parity test shares, none is a token, invoking testnames.Kept, its defined in internal/testnames
	for _, u := range testnames.Kept {
		if tokenUser(u) {
			t.Errorf("tokenUser(%q) = true, want false", u)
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

// check that every random Azure DevOps PAT shape as a URL's user is redacted, with its slashes plain or encoded
func TestURLUserinfoAdoPATs(t *testing.T) {
	for _, u := range randomUsers(500, 52, "abcdefghijklmnopqrstuvwxyz234567") {
		for _, sl := range append([]string{"/", `\\/`}, encodedSlashes...) {
			in := "https:" + sl + sl + u + "@dev.azure.com" + sl + "acme"
			// invoking judge and scrub, theyre defined in assign.go and scrub.go
			if judge(in) == "" || strings.Contains(scrub("name: shop\n"+in), u) {
				t.Errorf("%q: the PAT isnt redacted", in)
			}
		}
	}
}

// check how many random tokens of each shape tokenUser misses, at most the share each allows, logging the rate
func TestTokenUserMissRates(t *testing.T) {
	const b64url = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	const base36 = "abcdefghijklmnopqrstuvwxyz0123456789"
	for _, c := range []struct {
		name     string
		size     int
		alphabet string
		max      int
	}{
		{"base62 32", 32, b64url[:62], maxBase62Misses},
		{"base32 52", 52, "abcdefghijklmnopqrstuvwxyz234567", 0},
		{"base64url 43", 43, b64url, maxBase64URLMisses},
		{"base64url 32", 32, b64url, maxBase64URL32Misses},
		{"hex 40", 40, "0123456789abcdef", 0},
		{"base36 32", 32, base36, maxBase36Misses},
		{"base36 40", 40, base36, maxBase36x40Misses},
	} {
		missed := 0
		// going through the samples, counting the ones taken for a name
		for _, u := range randomUsers(5000, c.size, c.alphabet) {
			if !tokenUser(u) {
				missed++
			}
		}
		t.Logf("%s: %d of 5000 missed (%.2f%%)", c.name, missed, float64(missed)/50)
		if missed > c.max {
			t.Errorf("%s: tokenUser missed %d of 5000, want at most %d", c.name, missed, c.max)
		}
	}
}

// check how many tokens of a shape made of words or syllables tokenUser misses, a passphrase with digits, a pwgen-style pronounceable password and a known name before a random tail
// at most as many as it missed before runOnName, logging the rate
func TestTokenUserWordyMissRates(t *testing.T) {
	for _, c := range []struct {
		name  string
		users []string
		max   int
	}{
		{"passphrase 32", passphrases(5000, 32), maxPass32Misses},
		{"passphrase 40", passphrases(5000, 40), maxPass40Misses},
		{"passphrase 64", passphrases(5000, 64), maxPass64Misses},
		{"pronounceable 32", pronounceable(5000, 32), maxPron32Misses},
		{"pronounceable 40", pronounceable(5000, 40), maxPron40Misses},
		{"pronounceable 64", pronounceable(5000, 64), maxPron64Misses},
		{"name then random tail", randomTails(5000, "svcacctk8sprdusw2shop"), maxTailMisses},
		{"name, a dot and a random run of 12", dottedRuns(5000, 12), maxDotted12Misses},
		{"name, a dot and a random run of 14", dottedRuns(5000, 14), maxDotted14Misses},
		{"name, a dot and a random run of 16", dottedRuns(5000, 16), maxDotted16Misses},
	} {
		missed := 0
		// going through the samples, counting the ones taken for a name
		for _, u := range c.users {
			if !tokenUser(u) {
				missed++
			}
		}
		t.Logf("%s: %d of 5000 missed (%.2f%%)", c.name, missed, float64(missed)/50)
		if missed > c.max {
			t.Errorf("%s: tokenUser missed %d of 5000, want at most %d", c.name, missed, c.max)
		}
	}
}

// the most of 5000 TestTokenUserWordyMissRates allows missed, each as many as tokenUser missed before runOnName
// a passphrase or pronounceable password has too little entropy per character for the runs tokenUser measures, so most are missed either way
const (
	maxPass32Misses = 4708
	maxPass40Misses = 4645
	maxPass64Misses = 4747
	maxPron32Misses = 2996
	maxPron40Misses = 2444
	maxPron64Misses = 1590
	maxTailMisses   = 673
	// a random run beside a name is missed in none, as main missed none, it took the name for the token
	maxDotted12Misses = 0
	maxDotted14Misses = 0
	maxDotted16Misses = 0
)

// passphraseWords are the words passphrases joins, none of them in runOnWords
var passphraseWords = strings.Fields("apple river candle mountain orange window garden silver pencil rocket yellow forest bridge castle dragon summer winter thunder pocket marble hollow velvet copper falcon meadow harbor lantern puzzle saddle timber violet wander")

// passphrases makes n passphrases of length size, random words with a digit after about one in three, by a fixed seed
func passphrases(n, size int) []string {
	r := rand.New(rand.NewPCG(5, 6))
	out := make([]string, n)
	// making each passphrase
	for i := range out {
		var b strings.Builder
		for b.Len() < size {
			if r.IntN(3) == 0 {
				b.WriteByte(byte('0' + r.IntN(10)))
			} else {
				b.WriteString(passphraseWords[r.IntN(len(passphraseWords))])
			}
		}
		out[i] = b.String()[:size]
	}
	return out
}

// pronounceable makes n passwords of length size the way pwgen does, consonants and vowels in turn with a digit now and then, by a fixed seed
func pronounceable(n, size int) []string {
	consonants := strings.Fields("b c ch d f g gh h j k l m n ng p ph qu r s sh t th v w x z")
	vowels := strings.Fields("a ae ah ai e ee ei i ie o oh oo u")
	r := rand.New(rand.NewPCG(7, 8))
	out := make([]string, n)
	// making each password
	for i := range out {
		var b strings.Builder
		consonant := r.IntN(2) == 0
		for b.Len() < size {
			// checking if a digit comes next, about one in five
			if r.IntN(5) == 0 {
				b.WriteByte(byte('0' + r.IntN(10)))
				continue
			}
			if consonant {
				b.WriteString(consonants[r.IntN(len(consonants))])
			} else {
				b.WriteString(vowels[r.IntN(len(vowels))])
			}
			consonant = !consonant
		}
		out[i] = b.String()[:size]
	}
	return out
}

// dottedRuns makes n users of a run-on name, a dot and a random run of lower-case letters and digits of length size
func dottedRuns(n, size int) []string {
	out := randomUsers(n, size, "abcdefghijklmnopqrstuvwxyz0123456789")
	for i := range out {
		out[i] = "svcacctk8sprdusw2shopapi." + out[i]
	}
	return out
}

// randomTails makes n users of a name then 8 random lower-case letters and digits
func randomTails(n int, name string) []string {
	out := randomUsers(n, 8, "abcdefghijklmnopqrstuvwxyz0123456789")
	for i := range out {
		out[i] = name + out[i]
	}
	return out
}

// the most of 5000 random tokens TestTokenUserMissRates allows missed, a token whose runs are of low entropy, read as a name or change class too rarely
// 21 of 32 base62 characters are, 6 of 43 base64url characters and 33 of 32
const (
	maxBase62Misses      = 30
	maxBase64URLMisses   = 10
	maxBase64URL32Misses = 40
	maxBase36Misses      = 100
	maxBase36x40Misses   = 40
)

// check that tokenUser takes almost none of 2000 realistic account names for tokens, logging the rate
func TestTokenUserNames(t *testing.T) {
	var flagged []string
	// going through the names, collecting the ones taken for tokens
	for _, u := range testnames.Realistic(2000) {
		if tokenUser(u) {
			flagged = append(flagged, u)
		}
	}
	t.Logf("names: %d of 2000 taken for tokens (%.2f%%)", len(flagged), float64(len(flagged))/20)
	if len(flagged) > maxNameFlags {
		t.Errorf("tokenUser took %d of 2000 names for tokens, want at most %d, like %q", len(flagged), maxNameFlags, flagged[:min(5, len(flagged))])
	}
}

// maxNameFlags is the most of TestTokenUserNames' names that can be taken for tokens, 57 are
// nearly all are camel case with short words without a vowel, like DevDeployerStgWest2AdminArm64, the lower-case ones run together are runOnName's
const maxNameFlags = 65

// check that tokenUser takes few of the lower-case names with no separator for tokens, like 2025euw1k8smgmtstagingvault, logging the rate, 111 of 1339 were before runOnName
func TestTokenUserRunOnNames(t *testing.T) {
	var names, flagged []string
	// going through the names, keeping the lower-case ones with no separator and collecting the ones taken for tokens
	for _, u := range testnames.Realistic(20000) {
		if strings.ToLower(u) != u || strings.ContainsAny(u, "-_.~") {
			continue
		}
		names = append(names, u)
		if tokenUser(u) {
			flagged = append(flagged, u)
		}
	}
	t.Logf("run-on names: %d of %d taken for tokens", len(flagged), len(names))
	if len(flagged) > maxRunOnFlags {
		t.Errorf("tokenUser took %d of %d run-on names for tokens, want at most %d, like %q", len(flagged), len(names), maxRunOnFlags, flagged[:min(5, len(flagged))])
	}
}

// maxRunOnFlags is the most of TestTokenUserRunOnNames' names that can be taken for tokens, 11 are, runOnStretch rules them out to miss no random tail
const maxRunOnFlags = 11

// check that runOnName takes none of 200000 random lower-case tokens of 20 to 40 characters for words, it can take at most 1 in 2 to the runOnBits
func TestRunOnNameRandom(t *testing.T) {
	const base36 = "abcdefghijklmnopqrstuvwxyz0123456789"
	taken := 0
	// going through the lengths and the samples, counting the ones taken for words
	for _, size := range []int{20, 24, 32, 40} {
		for _, u := range randomUsers(50000, size, base36) {
			if runOnName(u) {
				taken++
			}
		}
	}
	if taken > 0 {
		t.Errorf("runOnName took %d of 200000 random tokens for words, want none", taken)
	}
}

// percentURLs are URLs encoded whole, as encodeURIComponent writes them, the scheme's colon and the userinfo's colon and @ encoded too, with the password each leaks
var percentURLs = []struct{ in, leak string }{
	{"https%3A%2F%2Fadmin%3As3cret%40db.acme.internal", "s3cret"},
	{"https%3a%2f%2fadmin%3as3cret%40db.acme.internal", "s3cret"},
	{"redis%3A%2F%2F%3As3cret%40cache", "s3cret"},
	{"next=postgres%3A%2F%2Fshop%3As3cret%2540x%40db.acme.internal%3A5432%2Fshop&x=1", "s3cret%2540x"},
	{"https%3A%2F%2Fadmin%3Ap%40ss%40db.acme.internal%2Fshop", "p%40ss"},
	{"callback=https%3A%2F%2Fa.io%2Fcb&dsn=redis%3A%2F%2F%3As3cret%40cache", "s3cret"},
	{"rate=100%&dsn=redis%3A%2F%2F%3As3cret%40cache", "s3cret"},
	// an encoded IPv6 or IDN host, userinfo encoded alone, the URL encoded twice, and a plain ' in the user, as encodeURIComponent leaves it
	{"postgres%3A%2F%2Fshop%3As3cret%40%5B%3A%3A1%5D%3A5432%2Fshop", "s3cret"},
	{"postgres%3A%2F%2Fshop%3As3cret%40%C3%A9cole.acme.io%3A5432%2Fshop", "s3cret"},
	{"https://admin%3As3cret%40db.acme.io/shop", "s3cret"},
	{"amqp://shop%3Ahunter2@cache", "hunter2"},
	{"https%253A%252F%252Fadmin%253As3cret%2540db.acme.io", "s3cret"},
	{"https%3A%2F%2Fo'brien%3As3cret%40cache", "s3cret"},
	// a URL encoded twice inside a query encoded once, its host ending at the once-level escape after it, an encoded @ in a user with its userinfo alone encoded,
	// a plain ' in the password and a URL shorter than 16 bytes
	{"next=https%3A%2F%2Fapp.acme.io%2Fcb%3Fdsn%3Dredis%253A%252F%252F%253As3cret" + "%2540cache%26x%3D1", "s3cret"},
	{"q%3D%7B%22dsn%22%3A%22redis%253A%252F%252F%253As3cret" + "%2540cache%22%7D", "s3cret"},
	{"https://alice%40acme.io%3As3cret" + "@db.acme.io", "s3cret"},
	{"postgres://shop%40acme-pg%3As3cret" + "@acme-pg.postgres.database.azure.com:5432/shop", "s3cret"},
	{"https%3A%2F%2Fo'brien%3As3'cret" + "%40cache", "s3'cret"},
	{"https://o'brien%3As3'cret" + "@cache", "s3'cret"},
	{"x://u%3Apw" + "%40h", "%3Apw"},
}

// percentKept are URLs encoded whole that hold no password, an image with a digest, a redirect URL and form fields with an @, a reference and a port before a path
var percentKept = []string{
	"https%3A%2F%2Fghcr.io%2Facme%2Fshop%3Av1%40sha256%3A" + strings.Repeat("0123abcd", 8),
	"https%3a%2f%2fghcr.io%2facme%2fshop%3av1%40sha256%3a0123abcd",
	"redirect_uri=https%3A%2F%2Fapp.acme.io%2Fcb&state=a%3Ab%40c",
	"q=https%3A%2F%2Fapp.acme.io%3Fx%3Ay%40z",
	"email=deploy%40acme.io&next=https%3A%2F%2Fapp.acme.io%2Fhome",
	"grant_type=authorization_code&redirect_uri=https%3A%2F%2Fapp.acme.io%2Fcb&code=abc%40def",
	"a=redis%3A%2F%2Fcache%3A6379&b=deploy%40acme.io",
	"https%3A%2F%2Fu%3A%24%7BPW%7D%40db.acme.internal",
	"https%3A%2F%2Fgit.acme.io%3A8443%2Facme%2Fshop.git%40v1.2.3",
	"redis%3A%2F%2F%3A%40cache",
	"name=a%3Ab%40c",
	// fields, encoded JSON, text and YAML around a URL encoded whole, whose user would run over them to the next colon
	"redirect_uri=https%3A%2F%2Fapp.acme.io&state=a%3Ab%40c",
	"client_id=shop&redirect_uri=https%3A%2F%2Fapp.acme.io&login_hint=urn%3Auser%3Aops" + "%40acme.io",
	"state=%7B%22returnTo%22%3A%22https%3A%2F%2Fapp.acme.io%22%2C%22email%22%3A%22ops" + "%40acme.io%22%7D",
	"state=%7B%22returnTo%22%3A%22https%3A%2F%2Fapp.acme.io%3A8443%22%2C%22email%22%3A%22ops" + "%40acme.io%22%7D",
	"%7B%22url%22%3A%22https%3A%2F%2Fgrafana.acme.io%22%2C%22owner%22%3A%22ops" + "%40acme.io%22%7D",
	"text=Alert%20from%20https%3A%2F%2Fgrafana.acme.io%20owner%3A%20ops" + "%40acme.io",
	"https://grafana.acme.io/explore?left=%7B%22datasource%22%3A%22prom%22%2C%22queries%22%3A%5B%7B%22expr%22%3A%22up%7Binstance%3D%5C%22https%3A%2F%2Fshop.acme.io%5C%22%7D%22%7D%5D%2C%22user%22%3A%22ops" + "%40acme.io%22%7D",
	"https%3A%2F%2Fprom.acme.io%20at%2012%3A30%20by%20ops" + "%40acme.io",
	"rd=https%3A%2F%2Fapp.acme.io&email=a%3Aops" + "%40acme.io",
	"https%3A%2F%2Facme.io%20mailto%3Aops" + "%40acme.io",
	"url%3A%20https%3A%2F%2Fgrafana.acme.io%0Aadmin%3A%20ops" + "%40acme.io%0A",
	"docker%3A%2F%2Fghcr.io%20shop%3Av1%40sha256%3A0123abcd",
	"https%3A%2F%2Fa.acme.io%3Buser%3Aops" + "%40acme.io",
	"https%3A%2F%2Fa.acme.io%7Ccontact%3Aops" + "%40acme.io",
	"ldaps%3A%2F%2Fldap.acme.io%2Ccn%3Dadmin%3Ax%40acme",
	"next=https%3A%2F%2Fapp.acme.io&a=b%3Ac%40d",
	"msg=https%3A%2F%2Fapp.acme.io+from+ops%3A+ops" + "%40acme.io",
	// a port before a path with the colon encoded, a query after a plain path, quoted fields, and the same shapes encoded twice
	"https://git.acme.io%3A8443/acme/shop.git@v1.2.3",
	"https://app.acme.io/cb?state=a%3Ab%40c",
	"'https%3A%2F%2Fapp.acme.io','a%3Ab%40c'",
	"redirect_uri%3Dhttps%253A%252F%252Fapp.acme.io%2526state%253Da%253Ab%2540c",
	"https%253A%252F%252Fghcr.io%252Facme%252Fshop%253Av1%2540sha256%253A0123abcd",
	"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db.acme.internal",
	"redis%3A%2F%2F%3A%40%22cache%22",
	// a Windows drive's path encoded whole, encoded twice and with its userinfo alone encoded
	"file%3A%2F%2FC%3A%2Fapp%2Fnode_modules%2F%40acme%2Fui%2Findex.js",
	"file%253A%252F%252FC%253A%252Fapp%252Fnode_modules%252F%2540acme%252Fui",
	"file://C%3A%2Fapp%2Fnode_modules%2F@acme/ui/index.js",
	"path%3Dfile%3A%2F%2FC%3A%2Flogs%2Fshop%402026-12-26.log",
	"path%253Dfile%253A%252F%252FC%253A%252Flogs%252Fshop%25402026-12-26.log",
	// a reference in a URL encoded twice inside a query, or after an encoded @ in a user, and a quote around a field
	"next=https%3A%2F%2Fapp.acme.io%2Fcb%3Fdsn%3Dredis%253A%252F%252Fu%253A%2524%257BPW%257D%2540cache%26x%3D1",
	"https://alice%40acme.io%3A%24%7BPW%7D@db.acme.io",
	"https%3A%2F%2Fapp.acme.io%3A'x'%40cache",
}

// check that a URL encoded whole has its password found by pattern, not only once the value is decoded, and redacted, and one with none is kept
// a value that doesnt decode, like one with a bare %, is judged by pattern alone
func TestURLUserinfoPercentEncoded(t *testing.T) {
	for _, c := range percentURLs {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(c.in); why == "" {
			t.Errorf("matchValue(%q) found nothing", c.in)
		}
		if out := scrub("name: shop\n" + c.in); strings.Contains(out, c.leak) || !strings.Contains(out, Placeholder) {
			t.Errorf("credential survived: %q", out)
		}
	}
	for _, in := range percentKept {
		if why := matchValue(in); why != "" {
			t.Errorf("matchValue(%q) = %q, want nothing", in, why)
		}
	}
}

// check that a URL with a password after many with a reference is still found and redacted, every match is checked as the gatekeeper does, with its userinfo plain, encoded alone, encoded whole or encoded twice
func TestURLPasswordAfterManyReferences(t *testing.T) {
	for _, c := range []struct{ kept, bad, sep string }{
		{"https://u:${PW}@db.acme.io", "https://u:s3cret" + "@db.acme.io", " "},
		{"https://u%3A%24%7BPW%7D@db.acme.io", "https://u%3As3cret" + "@db.acme.io", " "},
		{"https%3A%2F%2Fu%3A%24%7BPW%7D%40db.acme.io", "https%3A%2F%2Fu%3As3cret" + "%40db.acme.io", "&"},
		{"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db.acme.io", "https%253A%252F%252Fu%253As3cret" + "%2540db.acme.io", "&"},
		{"https://u:${PW}@db.acme.io", "https%3A//u:s3cret" + "@db.acme.io", " "},
		{"https%3A//u:${PW}@db.acme.io", "https://u:s3cret" + "%40db.acme.io", " "},
	} {
		for _, n := range []int{31, 32, 33, 100} {
			in := strings.Repeat(c.kept+c.sep, n) + c.bad
			// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
			if why := matchValue(in); why == "" {
				t.Errorf("%s after %d references: matchValue found nothing", c.bad, n)
			}
			if out := scrub("name: shop\n" + in); strings.Contains(out, "s3cret") {
				t.Errorf("%s after %d references: credential survived", c.bad, n)
			}
		}
	}
}

// listedAfterReference are lists of URLs whose first has a reference as its password and whose second has a real one, encoded whole, encoded twice or with its userinfo alone encoded
// the first URL's host runs on over the comma to the next scheme, so the second is searched again from the first's user, with a stray % after it so the value doesnt decode
var listedAfterReference = []string{
	"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db%252Chttps%253A%252F%252Fu%253As3cret" + "%2540db",
	"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db%252Chttps%253A%252F%252Fu%253As3cret" + "%2540db 100%",
	"https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3As3cret" + "%40db",
	"https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3As3cret" + "%40db 100%",
	"https://x%3A${PW}@db,https://y%3As3cret" + "@db",
	"https://x%3A${PW}@db,https://y%3As3cret" + "@db 100%",
	"https://x%3A${PW}@db,https://y%3As3cret" + "@db %ZZ",
}

// check that a URL with a password after one with a reference in a list is found and redacted, the first's host running on to it
func TestURLPasswordListedAfterReference(t *testing.T) {
	for _, in := range listedAfterReference {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(in); why == "" {
			t.Errorf("matchValue(%q) found nothing", in)
		}
		if out := scrub("name: shop\n" + in); strings.Contains(out, "s3cret") {
			t.Errorf("credential survived: %q", out)
		}
	}
}

// check that a token as the user in git's scp form after more than 32 account names is still found, every match is checked as the gatekeeper does
func TestScpTokenUserAfterManyNames(t *testing.T) {
	var b strings.Builder
	// going through 40 account names, each its own scp-form address
	for i := range 40 {
		fmt.Fprintf(&b, "deploy-bot-production-%02d@github.com:acme/shop.git ", i)
	}
	in := b.String() + uiHexToken + "@github.com:acme/shop.git"
	// invoking matchValue, its defined in patterns.go
	if why := matchValue(in); why == "" {
		t.Errorf("token after 40 names: matchValue found nothing")
	}
}

// partURLs are URLs encoded in part, the @ alone, the scheme's colon alone, or some of the colons, slashes and @ but not all, with the password each leaks
var partURLs = []struct{ in, leak string }{
	{"https://admin:s3cret" + "%40db.acme.io/shop", "s3cret"},
	{"redis://:s3cret" + "%40cache", "s3cret"},
	{"https://admin:p%40ss" + "%40db.acme.io", "p%40ss"},
	{"postgresql%3A//shop:s3cret" + "@db.acme.io:5432/shop", "s3cret"},
	{"https%3A//admin:s3cret" + "@db.acme.io", "s3cret"},
	{"postgresql%3a//shop:s3cret" + "@cache", "s3cret"},
	{"https%3A%2F%2Fadmin:s3cret" + "@db.acme.io%2Fshop", "s3cret"},
	{"https%3A%2F%2Fadmin%3As3cret" + "@db.acme.io", "s3cret"},
	{"https%3A//admin%3As3cret" + "%40db.acme.io/shop", "s3cret"},
	{"https:%2F%2Fadmin%3As3cret" + "%40db.acme.io", "s3cret"},
	{"https%3A/%2Fadmin:s3cret" + "%40db.acme.io", "s3cret"},
	{"next=https%3A//admin:s3cret" + "@db.acme.io&x=1", "s3cret"},
	// an @ encoded in a URL shorter than 16 bytes, an encoded @ in the user and a plain ' in the password
	{"ftp://u:pw" + "%40h", ":pw%40"},
	{"s3://%3Apw" + "%40db", "%3Apw%40"},
	{"https%3A//ops%40" + "acme.io:pw" + "@db.acme.io", ":pw@"},
	{"https://ops%40" + "acme.io%3Apw%40" + "db.acme.io", "%3Apw%40"},
	{"https%3A//o'brien:s3'cret" + "%40cache", "s3'cret"},
}

// partKept are URLs encoded in part that hold no password, a port before a path, an image, a query, an email in a path, a reference and a Windows drive's path
var partKept = []string{
	"https://app.acme.io:8443%2Facme%2Fshop%40v1",
	"https%3A//ghcr.io/acme/shop:v1@sha256:0123abcd",
	"https%3A//app.acme.io/cb?state=a:b@c",
	"https://app.acme.io/users/ops%40" + "acme.io",
	"mailto%3Aops%40" + "acme.io",
	"https%3A//u:${DB_PASSWORD}@db.acme.io",
	"https://u:%24%7BDB_PASSWORD%7D%40db.acme.io",
	"file%3A//C:%2Fapp%2Fnode_modules%2F@acme/ui",
	"file://C:%2Fapp%2Fnode_modules%2F%40acme%2Fui",
	"https%3A//git.acme.io:8443/acme/shop.git@v1.2.3",
	"text=see%20https%3A//app.acme.io%20from%20ops:x%40" + "acme.io",
	"https%3A//app.acme.io&from=ops:x%40" + "acme.io",
}

// check that a URL encoded in part has its password found and redacted, and one with none is kept
func TestURLUserinfoPartlyEncoded(t *testing.T) {
	for _, c := range partURLs {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(c.in); why == "" {
			t.Errorf("matchValue(%q) found nothing", c.in)
		}
		if out := scrub("name: shop\n" + c.in); strings.Contains(out, c.leak) || !strings.Contains(out, Placeholder) {
			t.Errorf("credential survived: %q", out)
		}
	}
	for _, in := range partKept {
		if why := matchValue(in); why != "" {
			t.Errorf("matchValue(%q) = %q, want nothing", in, why)
		}
	}
}

// check that a URL encoded in part with a password after a plain one with a reference in a list is found and redacted, the first's host running on over the separator to it
func TestPartURLListedAfterReference(t *testing.T) {
	for _, sep := range []string{",", ";", "|", "%2C"} {
		for _, port := range []string{"", ":5432"} {
			for _, tail := range []string{"", " 100%", " %ZZ"} {
				in := "https://u:${PW}@db" + port + sep + "https://x%3As3cret" + "@db" + port + tail
				// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
				if why := matchValue(in); why == "" {
					t.Errorf("matchValue(%q) found nothing", in)
				}
				if out := scrub("name: shop\n" + in); strings.Contains(out, "s3cret") {
					t.Errorf("credential survived: %q", out)
				}
			}
		}
	}
}

// check that an scp-form address that starts where the last ended is no address, the start of the value counts only at its start, as the gatekeeper has it
func TestScpTokenUserMidValueKept(t *testing.T) {
	for _, in := range []string{
		"deploy-bot-production-xx" + "@git.acme.io:k3x9q2m7v4p8z5r1t6w0q7m2x9kd4tz8w1pr" + "@github.com:acme/shop.git",
		"x deploy-bot-production-xx" + "@git.acme.io:k3x9q2m7v4p8z5r1t6w0q7m2x9kd4tz8w1pr" + "@github.com:acme/shop.git",
	} {
		// invoking matchValue, its defined in patterns.go
		if why := matchValue(in); why != "" {
			t.Errorf("matchValue(%q) = %q, want nothing", in, why)
		}
	}
}

// check that no pattern searched one match at a time from where the last ended has a ^ outside a class, it would match at each place a search starts
func TestRestartedPatternsUnanchored(t *testing.T) {
	for re := range everyMatch {
		// checking if its searched one match at a time
		if p := passwordPatterns[re]; slashSkips[re] == nil && (p == nil || !p.encoded) {
			continue
		}
		if src := strings.ReplaceAll(re.String(), "[^", "["); strings.Contains(src, "^") {
			t.Errorf("%s has a ^", re)
		}
	}
}

// drivePaths are Windows file URIs with an @ later in the path, whose drive letter a URL's pattern takes for the user and the path after it for the password
var drivePaths = []string{
	"file:///C:/app/node_modules/" + "@acme/ui/index.js",
	"import 'file:///D:/build/shop/node_modules/" + "@types/node/index.d.ts'",
	"--require file:///C:/agent/plugins/" + "@acme/otel/register.js",
	"file:///c:/ProgramData/acme/logs/shop" + "@2026-12-26.log",
	"file:///C:/Users/ops/AppData/Local/acme/shop" + "@1.4.0/bin",
	"jar:file:///C:/m2/repository/acme/shop.jar!/a" + "@b",
	"https:///C:/x" + "@y",
	"file:///C:/Users/ops/a:b" + "@c.txt",
	"file://C:/app/node_modules/" + "@acme/ui/index.js",
}

// check that a Windows file URI with an @ in its path is kept, its drive letter is no user and its path no password, and a one-letter user with a password is still found
func TestURLDrivePathKept(t *testing.T) {
	for _, in := range drivePaths {
		if why := judge(in); why != "" {
			t.Errorf("judge(%q) = %q, want nothing", in, why)
		}
	}
	for _, in := range []string{"https://u:s3cret@db", "https://C:s3cret@db", "file:///C:s3cret@db", "redis://a:/s3cret@db", "https://u:%2Fpw@db", "postgres://u:/q8Zr+Kx2Lw0Ya9Tb==@db.acme.internal:5432/shop"} {
		if judge(in) == "" {
			t.Errorf("judge(%q) found nothing", in)
		}
	}
}

// check that a plain URL's password holding a ' between letters or digits is found and redacted, and a quote around a URL isnt read as part of its password
func TestURLPasswordApostrophe(t *testing.T) {
	for _, in := range []string{
		"postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop",
		"postgres://app:q'Z7mK'2vL9" + "@db.acme.io/shop",
		"url = 'postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop'",
		`url = "postgres://app:q'Z7mK2vL9` + `@db.acme.io/shop"`,
	} {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(in); why == "" {
			t.Errorf("matchValue(%q) found nothing", in)
		}
		if out := scrub("name: shop\n" + in); strings.Contains(out, "Z7mK") {
			t.Errorf("credential survived: %q", out)
		}
	}
	// a URL in quotes keeps its closing quote, the password ends before it
	for _, c := range []struct{ in, want string }{
		{"'https://u:" + "Zq8vN2kLp4@db.acme.io'", "Zq8vN2kLp4"},
		{`"https://u:` + `Zq8vN2kLp4@db.acme.io"`, "Zq8vN2kLp4"},
		{"a='https://u:" + "${PW}@db.acme.io',b='x@y'", ""},
	} {
		why, start, end := matchSpan(currentSet, c.in)
		if got := c.in[start:end]; (why == "") != (c.want == "") || got != c.want {
			t.Errorf("matchSpan(%q) = %q %q, want %q", c.in, why, got, c.want)
		}
	}
}

// capLists are lists of URLs judged after maxPassedOver passed over, each with a password at its end, the earlier matches run on over the start of the next URL
// in their host, like https:/ or the https%3A of an encoded one, or in their password, a port and path then the next URL up to the last @
func capLists(n int, pw string) []string {
	return []string{
		strings.Repeat("https://u:${PW}@db.acme.io,", n) + "https://u:" + pw + "@db.acme.io",
		strings.Repeat("https://git.acme.io:8443/acme/shop.git@v1.2.3,", n) + "redis://u:" + pw + "@cache.acme.io",
		strings.Repeat("https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2C", n) + "https%3A%2F%2Fu%3A" + pw + "%40db",
		strings.Repeat("https://git.acme.io:8443/acme/shop.git,", n) + "redis://u:" + pw + "@cache.acme.io",
	}
}

// check that a URL with a password after a list of URLs passed over is found and redacted on each side of maxPassedOver and far past it
func TestURLPasswordAfterCap(t *testing.T) {
	const pw = "Zq8vN2kLp4Xr7Tw1"
	for _, n := range []int{31, 32, 33, 34, 100} {
		for _, in := range capLists(n, pw) {
			// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
			if why := matchValue(in); why == "" {
				t.Errorf("%d: matchValue(%.60q) found nothing", n, in)
			}
			if out := scrub("name: shop\n" + in); strings.Contains(out, pw) {
				t.Errorf("%d: credential survived in %.60q", n, in)
			}
		}
	}
}

// check that a URL whose own password holds a colon then a slash is found and redacted after a list of URLs passed over and after one too long to pass over
func TestURLPasswordSchemeAfterCap(t *testing.T) {
	// passwords holding a colon then one slash and then two, each starts what reads as a URL inside the secret
	const pw, pw2 = "Zq8v:/N2kLp4X", "Zq8v://N2kLp4X"
	// schemes a match starts inside of, one with a digit or a + first, a match starts at its first letter, and ones longer than the gatekeeper's urlPassword takes, it starts 21 before the colon
	schemes := []string{"redis", "1redis", "+redis", strings.Repeat("x", 25) + "redis", "a" + strings.Repeat("1", 25) + "redis"}
	for _, scheme := range schemes {
		for _, n := range []int{31, 32, 33, 40} {
			for _, in := range []string{
				strings.Repeat("https://git.acme.io:8443/acme/shop.git,", n) + scheme + "://u:" + pw + "@cache.acme.io",
				strings.Repeat("https://git.acme.io:8443/acme/shop.git,", n) + scheme + "://u:" + pw2 + "@cache.acme.io",
				"https://git.acme.io:8443/" + strings.Repeat("a", 4100) + "," + scheme + "://u:" + pw + "@cache.acme.io",
				"https://git.acme.io:8443/" + strings.Repeat("a", 4100) + "," + scheme + "://u:" + pw2 + "@cache.acme.io",
			} {
				// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
				if why := matchValue(in); why == "" {
					t.Errorf("%d: matchValue(%.60q) found nothing", n, in)
				}
				if out := scrub("name: shop\n" + in); strings.Contains(out, "N2kLp4X") {
					t.Errorf("%d: credential survived in %.60q", n, in)
				}
			}
		}
	}
}

// hostEnds are what can follow the host of a URL encoded whole or encoded twice, a comma, a stray %, a semicolon, a paren, a quote, a space or the end of the string
// a stray % keeps the value from decoding, so the URL is found by pattern alone, as a plain host holding one is
var hostEnds = []string{",%Zfoo", ",", "%Z", "%", "%2", "%2G", ";", ")", "'", `"`, " ", "\t", ""}

// check that a URL encoded whole or encoded twice has its password found and redacted whatever follows its host, and one with a reference is still kept
func TestURLPasswordHostEnds(t *testing.T) {
	for _, form := range []struct{ start, at, ref string }{
		{"x%3A%2F%2Fu%3A", "%40cache", "%24%7BPW%7D"},
		{"x%253A%252F%252Fu%253A", "%2540cache", "%2524%257BPW%257D"},
	} {
		for _, end := range hostEnds {
			in := form.start + "Hunter2Hunter2" + form.at + end
			// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
			if why := matchValue(in); why == "" {
				t.Errorf("matchValue(%q) found nothing", in)
			}
			if out := scrub("name: shop\n" + in); strings.Contains(out, "Hunter2Hunter2") {
				t.Errorf("credential survived: %q", out)
			}
			if kept := form.start + form.ref + form.at + end; matchValue(kept) != "" {
				t.Errorf("matchValue(%q) = %q, want nothing", kept, matchValue(kept))
			}
		}
	}
}

// strayEndInputs are URLs right after a URL whose host ends at a stray %, the next URL's scheme starting right after it, and URLs whose password starts with an @
// each holds Hunter2Hunter2 as a password, every one of which must be found and redacted
var strayEndInputs = []string{
	strayRef + "%Fs3%3A%2F%2Fu%3AHunter2Hunter2%40bucket",
	strayRef + "%2s3%3A%2F%2Fu%3AHunter2Hunter2%40bucket",
	strayRef + "%Fg1%3A%2F%2Fu%3AHunter2Hunter2%40bucket",
	strayRef + "%z%3A%2F%2Fu%3AHunter2Hunter2%40bucket",
	"https%3A%2F%2Fu%3A%24%7BPW%7D%40dbhttps%F%3A%2F%2Fu%3AHunter2Hunter2%40cache",
	"redis%253A%252F%252F%253A%2524%257BPW%257D%2540cache%a%253A%252F%252Fu%253AHunter2Hunter2%2540cache",
	"redis%253A%252F%252F%253A%2524%257BPW%257D%2540cache%Fs3%253A%252F%252Fu%253AHunter2Hunter2%2540cache",
	"redis%253A%252F%252F%253A%2524%257BPW%257D%2540cache%25Fs3%253A%252F%252Fu%253AHunter2Hunter2%2540cache",
	"https%3A%2F%2F%3A%24%7BPW%7D%40db%https-%3A%2F%2Fu%3A%24%7BPW%7D%40db://u:@Hunter2Hunter2@",
	"https://,:@%25Zdbhttps%3A%2F%2Fu%3A%24%7BPW%7Dcache%40db%httpsu:Hunter2Hunter2@db,",
	"https://u:@Hunter2Hunter2@db/shop",
	"https%3A%2F%2Fu%3AHunter2Hunter2%40db%Fs3%3A%2F%2Fu%3AHunter2Hunter2%40bucket",
	"redis%253A%252F%252Fu%253AHunter2Hunter2%2540cache%25Fs3%253A%252F%252Fu%253AHunter2Hunter2%2540cache",
}

// strayRef is a URL encoded whole with a reference as its password
const strayRef = "https%3A%2F%2Fu%3A%24%7BPW%7D%40db"

// check that a password in a URL right after one whose host ends at a stray % is found and redacted, as the end can take what starts the next URL's scheme
func TestURLPasswordAfterStrayHostEnd(t *testing.T) {
	for _, in := range strayEndInputs {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(in); why == "" {
			t.Errorf("matchValue(%q) found nothing", in)
		}
		if out := scrub("name: shop\n" + in); strings.Contains(out, "Hunter2Hunter2") {
			t.Errorf("credential survived: %q", out)
		}
	}
}

// atPasswordInputs are URLs whose password is @s alone or starts with one, each must be found
var atPasswordInputs = []string{
	"https://u:@@db",
	"https://u:@@Zq8vN2kLp4X",
	"https://u:@@Zq8vN2kLp4X@db",
	"redis://:@@cache",
	"https://u:@Hunter2Hunter2@db",
	"x%3a%2f%2fu%3a%24%28VAR%29%40db.acme.io,%Zfoos3://git:@@Zq8vN2kLN2kLp4X%4X%40db%3F",
}

// atRefInputs are URLs with an empty password and an @ in the path, like a git ref, the collector takes the @ and path as the password, so each is redacted
var atRefInputs = []string{
	"git+https://ops:@github.com/acme/shop.git@v1.2.3",
	"https://user:@host/path@v1",
	"https://acme.io:@acme/shop@1.2.3",
	"https://u:@db.acme.io/x?mail=ops@example.com",
}

// check that a URL whose password is @s alone or starts with one, or is empty with an @ in the path, is found and redacted
func TestURLPasswordAtStart(t *testing.T) {
	for _, in := range atPasswordInputs {
		// invoking matchValue and scrub, theyre defined in patterns.go and scrub.go
		if why := matchValue(in); why == "" {
			t.Errorf("matchValue(%q) found nothing", in)
		}
		if out := scrub("name: shop\n" + in); strings.Contains(out, "Zq8vN2kLp4X@") || strings.Contains(out, "Hunter2") {
			t.Errorf("credential survived: %q", out)
		}
	}
	for _, in := range atRefInputs {
		if why := matchValue(in); why == "" {
			t.Errorf("matchValue(%q) found nothing", in)
		}
		if out := scrub("name: shop\n" + in); strings.Contains(out, in) {
			t.Errorf("URL kept whole: %q", out)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
