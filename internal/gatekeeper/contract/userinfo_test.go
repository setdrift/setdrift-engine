// tests that the gatekeeper's detector finds a credential in a URL's userinfo, a password of any length or a user thats itself a token, and keeps an account name or an @ in a path

package contract

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"
	"testing"
)

// fake tokens, built here and never written whole in the source, so secret scanners dont flag this file
// each address is split at its @ for the same reason
var (
	// uiAdoPAT has the shape of an Azure DevOps PAT, 52 lower-case base32 characters
	uiAdoPAT = "ujzdegxdncf32" + "epf3dhodzdoci" + "s2jhtlgmxgedn" + "73u55xtplpft7"
	// uiLowPAT is an Azure DevOps PAT shape whose runs read as words run together
	uiLowPAT = "pxi43ymhgj3v7" + "uouktolilrve6" + "2fnnmomayaqfj" + "owndyvwipjxx6"
	// uiHexToken has the shape of a 40-character hex token
	uiHexToken = "fe228f219e" + "9cb0eb53f1" + "6947ccf25e" + "c84d8dbc74"
	// uiRandomToken has the shape of a random 32-character base62 token
	uiRandomToken = "4VucSmEH" + "gaKwVJ7f" + "aC9qEwjk" + "y40UVsWm"
	// uiBase64Pass is a password in base64 with a slash, a plus and an equals sign
	uiBase64Pass = "aB3/" + strings.Repeat("Kx9+", 5) + "Qw=="
	// uiSentryKey has the shape of a Sentry DSN's public key, 32 hex characters, safe to publish
	uiSentryKey = "9f3c2a71" + "b8e44d05" + "a6c1e7f2" + "b03d8e4a"
	// uiNullGUID is the user Azure Container Registry takes with a token as the password
	uiNullGUID = strings.Repeat("0", 8) + "-" + strings.Repeat("0000-", 3) + strings.Repeat("0", 12)
	// uiGhToken has the shape of a GitHub token
	uiGhToken = "ghp" + "_" + strings.Repeat("A1b2C3", 6)
	// uiBase36Token has the shape of a random 32-character token of lower-case letters and digits
	uiBase36Token = "q7m2x9kd" + "4tz8w1pr" + "6vb3nj0c" + "5yh8fs2g"
	// uiBase36Word is a random lower-case token with a word inside it
	uiBase36Word = "k3x9shopq2m7" + "v4p8z5r1t6w0"
	// uiNameTail is a name then a random tail, which the words dont cover
	uiNameTail = "svcacctk8sprdusw2shop" + "q7m2x9kd"
)

// check that each URL with a credential in its userinfo hits, as it is and inside one layer of base64
func TestDetectURLUserinfo(t *testing.T) {
	for _, c := range []struct{ name, in, rule string }{
		{"short password", "https://u:pw" + "@git.acme.io/acme/shop", "url-password"},
		{"one-character password", "https://u:p" + "@git.acme.io/acme/shop", "url-password"},
		{"short password oci", "oci://u:pw" + "@registry.acme.io/charts", "url-password"},
		{"empty user", "redis://:pw" + "@redis.acme.io:6379", "url-password"},
		{"base64 password", "https://x-token-auth:" + uiBase64Pass + "@bitbucket.org/acme/shop.git", "url-password"},
		{"password with a slash", "https://deploy:s3cret/pass" + "@git.acme.io/acme/shop", "url-password"},
		{"password that starts with a dollar sign", "https://u:$ecretPassw0rd" + "@git.acme.io/acme/shop", "url-password"},
		{"password after a word and a slash", "https://deploy:http/x" + "@git.acme.io/acme/shop", "url-password"},
		{"oauth2 short token", "https://oauth2:abc" + "@gitlab.com/acme/shop.git", "url-password"},
		{"azure devops pat as user", "https://" + uiAdoPAT + "@dev.azure.com/acme/shop/_git/shop", "url-token-user"},
		{"hex token as user", "https://" + uiHexToken + "@bitbucket.org/acme/shop.git", "url-token-user"},
		{"random token as user", "https://" + uiRandomToken + "@bitbucket.org/acme/shop.git", "url-token-user"},
		{"token user with x-oauth-basic", "https://" + uiRandomToken + ":x-oauth-basic" + "@github.com/acme/shop.git", "url-token-user"},
		{"scp form token user", uiAdoPAT + "@ssh.dev.azure.com:v3/acme/shop/shop", "url-token-user"},
		{"scp form token user in text", "repo: " + uiHexToken + "@bitbucket.org:acme/shop.git", "url-token-user"},
		// a GitHub token is a format of its own, wherever it is
		{"github token as user", "https://" + uiGhToken + "@github.com/acme/shop.git", "github-token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := detect("name: shop\n" + c.in + "\ninterval: 5m"); got != c.rule {
				t.Errorf("detect(%q) = %q, want %q", c.in, got, c.rule)
			}
			enc := base64.StdEncoding.EncodeToString([]byte("some padding here " + c.in + " and some more padding"))
			if got := detect(enc); got != c.rule {
				t.Errorf("in base64: got %q, want %q", got, c.rule)
			}
		})
	}
}

// check that an account name as a URL's user, an @ in a path, an email and the collector's marker in each place never hit
func TestDetectURLUserinfoKept(t *testing.T) {
	for _, in := range []string{
		"git" + "@github.com:acme/shop.git",
		"ssh://git" + "@github.com/acme/shop.git",
		"ssh://git" + "@ssh.dev.azure.com/v3/acme/shop/shop",
		"https://oauth2" + "@gitlab.com/acme/shop.git",
		"https://x-access-token" + "@github.com/acme/shop.git",
		"https://x-token-auth" + "@bitbucket.org/acme/shop.git",
		"https://AWS" + "@123456789012.dkr.ecr.us-east-1.amazonaws.com",
		"https://_json_key" + "@us-docker.pkg.dev/acme/charts",
		"https://deploy" + "@git.acme.io/acme/shop.git",
		"https://deploy-bot-production" + "@git.acme.io/acme/shop.git",
		"https://svc-shop-ci-2024-prod" + "@git.acme.io/acme/shop.git",
		"https://ServiceAccountForCiCd" + "@git.acme.io/acme/shop.git",
		"https://alice%" + "40acme.io" + "@git.acme.io/acme/shop.git",
		"https://registry.npmjs.org/%40acme/shop",
		"https://registry.npmjs.org/" + "@acme/shop",
		"oci://ghcr.io/acme/shop" + "@sha256:" + strings.Repeat("ab12", 16),
		"oci://registry.acme.io:5000/charts/shop" + "@sha256:" + strings.Repeat("ab12", 16),
		"https://github.com/acme/shop.git" + "@v1.2.3",
		"https://git.acme.io:8443/acme/shop.git" + "@v1.2.3",
		"git+https://github.com/acme/shop.git" + "@v1.2.3",
		"https://git.acme.io/shop.git?token=${GIT_TOKEN}",
		"https://oauth2:${GIT_TOKEN}" + "@gitlab.com/acme/shop.git",
		"https://${GIT_USER}" + "@git.acme.io/acme/shop.git",
		"ghcr.io/acme/shop" + "@sha256:" + strings.Repeat("ab12", 16),
		"owner: platform-team" + "@acme.io",
		"contact platform.oncall.engineering" + "@acme.io: weekdays",
		`{"url":"https://acme.io","owner":"x" + "@acme.io"}`,
		"http://[::1]:8080/a" + "@b",
		"https://SETDRIFT_REDACTED" + "@dev.azure.com/acme/shop/_git/shop",
		"https://SETDRIFT_REDACTED:SETDRIFT_REDACTED" + "@github.com/acme/shop.git",
		"SETDRIFT_REDACTED" + "@ssh.dev.azure.com:v3/acme/shop/shop",
		"https://u:SETDRIFT_REDACTED" + "@git.acme.io/acme/shop",
		"https://u:${DB_USER}$DB_PASSWORD" + "@git.acme.io/acme/shop",
		"https://u:${DB_USER}${DB_PASSWORD}" + "@git.acme.io/acme/shop",
		"https://" + uiSentryKey + "@o123456.ingest.sentry.io/4504",
		"SENTRY_DSN=https://" + uiSentryKey + "@o123456.ingest.sentry.io/4504",
		"abfss://shopdata2024archive7x" + "@acmeshop.dfs.core.windows.net/raw/orders",
		"wasbs://k3x9q2m7v4p8shopraw01" + "@acmeshop.blob.core.windows.net/raw",
		"https://" + uiNullGUID + "@acme.azurecr.io",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
		enc := base64.StdEncoding.EncodeToString([]byte("some padding here " + in + " and some more padding"))
		if got := detect(enc); got != "" {
			t.Errorf("%q in base64 = %q, want nothing", in, got)
		}
	}
}

// check that a credential after many harmless URLs in one value still hits, every URL is checked
func TestDetectURLUserinfoAfterMany(t *testing.T) {
	for _, c := range []struct{ name, harmless, bad, rule string }{
		{"password", "https://u:${DB_PASSWORD}" + "@git.acme.io/acme/shop", "https://u:pw" + "@git.acme.io/acme/shop", "url-password"},
		{"token user", "https://deploy" + "@git.acme.io/acme/shop.git", "https://" + uiAdoPAT + "@dev.azure.com/acme/shop/_git/shop", "url-token-user"},
	} {
		s := strings.Repeat(c.harmless+"\n", 16) + c.bad
		if got := detect(s); got != c.rule {
			t.Errorf("%s: the 17th URL: got %q, want %q", c.name, got, c.rule)
		}
	}
}

// check that a URL with a password after many with a reference still hits, with its userinfo plain, encoded alone, encoded whole or encoded twice
func TestDetectURLPasswordAfterManyReferences(t *testing.T) {
	for _, c := range []struct{ kept, bad, sep string }{
		{"https://u:${PW}@db.acme.io", "https://u:s3cret" + "@db.acme.io", " "},
		{"https://u%3A%24%7BPW%7D" + "@db.acme.io", "https://u%3As3cret" + "@db.acme.io", " "},
		{"https%3A%2F%2Fu%3A%24%7BPW%7D%40db.acme.io", "https%3A%2F%2Fu%3As3cret" + "%40db.acme.io", "&"},
		{"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db.acme.io", "https%253A%252F%252Fu%253As3cret" + "%2540db.acme.io", "&"},
		{"https://u:${PW}@db.acme.io", "https%3A//u:s3cret" + "@db.acme.io", " "},
		{"https%3A//u:${PW}@db.acme.io", "https://u:s3cret" + "%40db.acme.io", " "},
	} {
		for _, n := range []int{31, 32, 33, 100} {
			if got := detect(strings.Repeat(c.kept+c.sep, n) + c.bad); got != "url-password" {
				t.Errorf("%s after %d references = %q, want url-password", c.bad, n, got)
			}
		}
	}
}

// check that a URL with a password after one with a reference in a list hits, the first's host running on to it, encoded whole, encoded twice or with its userinfo alone encoded
func TestDetectURLPasswordListedAfterReference(t *testing.T) {
	for _, in := range []string{
		"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db%252Chttps%253A%252F%252Fu%253As3cret" + "%2540db",
		"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db%252Chttps%253A%252F%252Fu%253As3cret" + "%2540db 100%",
		"https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3As3cret" + "%40db",
		"https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3As3cret" + "%40db 100%",
		"https://x%3A${PW}@db,https://y%3As3cret" + "@db",
		"https://x%3A${PW}@db,https://y%3As3cret" + "@db %ZZ",
	} {
		if got := detect(in); got != "url-password" {
			t.Errorf("%q = %q, want url-password", in, got)
		}
	}
}

// check that a token as the user in git's scp form after more than 32 account names hits
func TestDetectScpTokenUserAfterManyNames(t *testing.T) {
	in := ""
	for i := range 40 {
		in += fmt.Sprintf("deploy-bot-production-%02d@github.com:acme/shop.git ", i)
	}
	if got := detect(in + uiHexToken + "@github.com:acme/shop.git"); got != "url-token-user" {
		t.Errorf("token after 40 names = %q, want url-token-user", got)
	}
}

// check that a URL encoded in part with a password after a plain one with a reference in a list hits, the first's host running on over the separator to it
func TestDetectPartURLListedAfterReference(t *testing.T) {
	for _, sep := range []string{",", ";", "|", "%2C"} {
		for _, port := range []string{"", ":5432"} {
			for _, tail := range []string{"", " 100%", " %ZZ"} {
				in := "https://u:${PW}@db" + port + sep + "https://x%3As3cret" + "@db" + port + tail
				if got := detect(in); got != "url-password" {
					t.Errorf("%q = %q, want url-password", in, got)
				}
			}
		}
	}
}

// encodedSlashes are the slashes after a scheme encoded each way a URL can hold them, as one URL inside another URL's query, a JSON string or HTML writes them
var encodedSlashes = []string{`\/`, `\\/`, `\\\\\\\/`, `%2F`, `%2f`, `\u002f`, `\u002F`, `\\u002f`, `\x2f`, `\x2F`, `&#x2F;`, `&#x2f;`, `&#47;`}

// check that a URL whose slashes are escaped or encoded hits as a plain one does, a password or a token as its user, and an account name, an @ in a path or a port before a path doesnt
func TestDetectURLUserinfoEncodedSlashes(t *testing.T) {
	for _, sl := range encodedSlashes {
		for _, c := range []struct{ name, in, rule string }{
			{"password", "https:" + sl + sl + "u:pw" + "@git.acme.io" + sl + "acme", "url-password"},
			{"token as user", "https:" + sl + sl + uiAdoPAT + "@dev.azure.com" + sl + "acme" + sl + "shop", "url-token-user"},
		} {
			if got := detect("name: shop\n" + c.in); got != c.rule {
				t.Errorf("%s with %s: detect(%q) = %q, want %q", c.name, sl, c.in, got, c.rule)
			}
		}
		for _, in := range []string{
			"https:" + sl + sl + "git.acme.io" + sl + "acme" + sl + "shop.git",
			"https:" + sl + sl + "deploy" + "@git.acme.io" + sl + "acme" + sl + "shop.git",
			"https:" + sl + sl + "git.acme.io" + sl + "acme" + sl + "shop.git" + "@v1.2.3",
			"https:" + sl + sl + "git.acme.io:8443" + sl + "acme" + sl + "shop.git" + "@v1.2.3",
			"https:" + sl + sl + "oauth2:${GIT_TOKEN}" + "@gitlab.com" + sl + "acme",
		} {
			if got := detect(in); got != "" {
				t.Errorf("detect(%q) = %q, want nothing", in, got)
			}
		}
	}
}

// check that a match whose user holds the scheme's own encoded slash is passed over, and that a credential after it or with a slash of another form is still found
func TestDetectURLUserinfoPastHost(t *testing.T) {
	for _, in := range []string{
		"redirect_uri=https:%2F%2Fapp.acme.io%2Fcb&state=a:b@c",
		"https:%2F%2Fghcr.io%2Facme%2Fshop:v1.2.3@sha256:0123abcd",
		"https:%2F%2Fdocker.io%2Flibrary%2Facme-shop:1.4@sha256:" + strings.Repeat("0123abcd", 8),
		`{"u":"https:\u002f\u002fghcr.io\u002facme\u002fshop:v1@sha256:0123"}`,
		"https:&#x2F;&#x2F;" + uiAdoPAT + ":8443&#x2F;acme" + "@git.acme.io&#x2F;acme",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
	for _, c := range []struct{ in, rule string }{
		{"https:%2F%2Fadmin:s3cret" + "@db.acme.internal", "url-password"},
		{"https:%2F%2Fa.io%2Fcb&next=https:%2F%2Fu:s3cretpw" + "@git.acme.io", "url-password"},
		{"https:%2F%2Fdeploy:s3cret%252Fpass" + "@git.acme.io%2Facme", "url-password"},
		{"https:%2F%2Fu%252Fx:s3cretpw" + "@git.acme.io%2Facme", "url-password"},
		{`https:\\u002f\\u002fu\u002fx:s3cretpw` + `@git.acme.io`, "url-password"},
		{"https:%2F%2F" + uiAdoPAT + "@dev.azure.com%2Facme&next=https:%2F%2Fghcr.io%2Facme:v1@x", "url-token-user"},
	} {
		if got := detect(c.in); got != c.rule {
			t.Errorf("detect(%q) = %q, want %q", c.in, got, c.rule)
		}
	}
}

// check that after maxPassedOver matches passed over the rest are judged as they are, and so is one longer than maxPassedLen, so a string is searched a bounded number of times
func TestDetectURLUserinfoPassedOverBound(t *testing.T) {
	in := strings.Repeat("https:%2F%2Fa.io%2Fcb&x=", maxPassedOver+1) + "a:b@c"
	if got := detect(in); got != "url-password" {
		t.Errorf("detect after %d passed over = %q, want url-password", maxPassedOver+1, got)
	}
	if got := detect(strings.Repeat("https:%2F%2Fa.io%2Fcb&x=", maxPassedOver-1) + "a:b@c"); got != "" {
		t.Errorf("detect after %d passed over = %q, want nothing", maxPassedOver-1, got)
	}
	if got := detect("https:%2F%2Fa.io%2F" + strings.Repeat("x", maxPassedLen) + ":b@c"); got != "url-password" {
		t.Errorf("detect of a match longer than maxPassedLen = %q, want url-password", got)
	}
}

// check that a URL with a password and an empty user hits as the whole string, however short, with its scheme's slashes plain, escaped or encoded
// and that an empty password, a port before the @, git's scp form and a reference as the password dont
func TestDetectURLEmptyUser(t *testing.T) {
	for _, c := range []struct{ in, rule string }{
		{"s3://:pw" + "@redis", "url-password"},
		{"redis://:pw" + "@db", "url-password"},
		{"redis://:s3cret" + "@cache.acme.internal:6379", "url-password"},
		{"s3:%2F%2F:pw" + "@redis", "url-password"},
		{`s3:\/\/:pw` + "@redis", "url-password"},
		{`s3:\u002f\u002f:pw` + "@redis", "url-password"},
		{"s3:&#x2F;&#x2F;:pw" + "@redis", "url-password"},
		{"a://:pw" + "@b", "url-password"},
		{"x://u:pw" + "@cache.acme.internal", "url-password"},
		// a bare variable is a value, as the collector has it, $uperS3cret could be a password as easily as a shell variable
		{"z://u:$PW" + "@cache.acme.internal:6379", "url-password"},
		{"redis://:$PW" + "@cache", "url-password"},
		{"https://u:$DB_PASSWORD" + "@git.acme.io/acme/shop", "url-password"},
		{"redis://:$PW${X}" + "@cache", "url-password"},
		// no host after the @, as the collector has it
		{"a://:pw" + "@", "url-password"},
		{"a://:p" + "@ x", "url-password"},
		{"a://:p" + "@/x", "url-password"},
		{"redis://:$(PW)" + "@cache", ""},
		{"redis://:${PW}" + "@", ""},
		{`C://Users/acme` + "@shop", ""},
		{"x://deploy" + "@cache.acme.internal", ""},
		{"redis://:" + "@cache", ""},
		{"redis://:" + "@cache.acme.internal:6379", ""},
		{"redis://:6379/0" + "@cache", ""},
		{"cache:6379" + "@acme.internal", ""},
		{"git" + "@github.com:acme/shop", ""},
		{"redis://:${PW}" + "@cache", ""},
		{"redis://:" + marker + "@cache", ""},
		{"user" + "@acme.io", ""},
	} {
		if got := detect(c.in); got != c.rule {
			t.Errorf("detect(%q) = %q, want %q", c.in, got, c.rule)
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
		{uiLowPAT, true},
		{uiHexToken, true},
		{uiRandomToken, true},
		{uiGhToken, true},
		{uiSentryKey, false},
		{strings.ReplaceAll(uiNullGUID, "-", ""), false},
		{uiNullGUID, false},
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
		{"svcacctk8sprdusw2shop", false},
		{"prdusw2shopprdk8sbot", false},
		{"2025euw1k8smgmtstagingvault", false},
		{"nightlyreportexporterwarehouse2024", false},
		{uiBase36Token, true},
		{uiBase36Word, true},
		{"svcacctk8sprdusw2shopapi." + "k9x2m4q8z1w7p3r5", true},
		{"svcacctk8sprdusw2shopapi." + "k9x2m4q8z1w7p3", true},
		{"svcacctk8sprdusw2shopapi." + "Kx9mQ2vR7tLp", true},
		{"svcacctk8sprdusw2shopapi.prod-usw2", false},
		{"svcacctk8sprdusw2shopapi.postgresql2024", false},
		{uiNameTail, true},
		{"alice%" + "40acme.io", false},
		{"${GIT_USER}", false},
		{marker, false},
	} {
		if got := tokenUser(c.user); got != c.want {
			t.Errorf("tokenUser(%q) = %v, want %v", c.user, got, c.want)
		}
	}
}

// adoPATs makes n random Azure DevOps PAT shapes, 52 lower-case base32 characters, by a fixed seed so a run can be repeated
func adoPATs(n int) []string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz234567"
	r := rand.New(rand.NewPCG(3, 4))
	out := make([]string, n)
	// making each one
	for i := range out {
		b := make([]byte, 52)
		for j := range b {
			b[j] = alphabet[r.IntN(len(alphabet))]
		}
		out[i] = string(b)
	}
	return out
}

// check that every random Azure DevOps PAT shape is a token, as a URL's user with its slashes plain or encoded
func TestDetectAdoPATs(t *testing.T) {
	for _, u := range adoPATs(5000) {
		if !tokenUser(u) {
			t.Errorf("tokenUser(%q) = false, want true", u)
			continue
		}
		for _, sl := range []string{"/", `\/`, "%2F", "&#47;"} {
			if in := "https:" + sl + sl + u + "@dev.azure.com" + sl + "acme"; detect(in) != "url-token-user" {
				t.Errorf("detect(%q) = %q, want url-token-user", in, detect(in))
			}
		}
	}
}

// check that a URL encoded in part, the @ alone, the scheme's colon alone, or some of the colons, slashes and @ but not all, hits when it holds a password, and is kept when it holds none
func TestDetectURLPartlyEncoded(t *testing.T) {
	for _, in := range []string{
		"https://admin:s3cret" + "%40db.acme.io/shop",
		"redis://:s3cret" + "%40cache",
		"https://admin:p%40ss" + "%40db.acme.io",
		"postgresql%3A//shop:s3cret" + "@db.acme.io:5432/shop",
		"https%3A//admin:s3cret" + "@db.acme.io",
		"postgresql%3a//shop:s3cret" + "@cache",
		"https%3A%2F%2Fadmin:s3cret" + "@db.acme.io%2Fshop",
		"https%3A%2F%2Fadmin%3As3cret" + "@db.acme.io",
		"https%3A//admin%3As3cret" + "%40db.acme.io/shop",
		"https:%2F%2Fadmin%3As3cret" + "%40db.acme.io",
		"https%3A/%2Fadmin:s3cret" + "%40db.acme.io",
		"next=https%3A//admin:s3cret" + "@db.acme.io&x=1",
		// an @ encoded in a URL shorter than 16 bytes, an encoded @ in the user and a plain ' in the password
		"ftp://u:pw" + "%40h",
		"s3://%3Apw" + "%40db",
		"https%3A//ops%40" + "acme.io:pw" + "@db.acme.io",
		"https://ops%40" + "acme.io%3Apw%40" + "db.acme.io",
		"https%3A//o'brien:s3'cret" + "%40cache",
	} {
		if got := detect(in); got != "url-password" {
			t.Errorf("detect(%q) = %q, want url-password", in, got)
		}
	}
	for _, in := range []string{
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
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
}

// check that a URL encoded whole, as encodeURIComponent writes it, hits when it holds a password, and is kept when it holds none
func TestDetectURLPercentEncoded(t *testing.T) {
	for _, in := range []string{
		"https%3A%2F%2Fadmin%3As3cret" + "%40db.acme.internal",
		"https%3a%2f%2fadmin%3as3cret" + "%40db.acme.internal",
		"redis%3A%2F%2F%3As3cret" + "%40cache",
		"next=postgres%3A%2F%2Fshop%3As3cret%2540x" + "%40db.acme.internal%3A5432%2Fshop&x=1",
		"https%3A%2F%2Fadmin%3Ap%40ss" + "%40db.acme.internal%2Fshop",
		"callback=https%3A%2F%2Fa.io%2Fcb&dsn=redis%3A%2F%2F%3As3cret" + "%40cache",
		"rate=100%&dsn=redis%3A%2F%2F%3As3cret" + "%40cache",
		// an encoded IPv6 or IDN host, userinfo encoded alone, the URL encoded twice, and a plain ' in the user
		"postgres%3A%2F%2Fshop%3As3cret%40%5B%3A%3A1%5D%3A5432%2Fshop",
		"postgres%3A%2F%2Fshop%3As3cret%40%C3%A9cole.acme.io%3A5432%2Fshop",
		"https://admin%3As3cret" + "%40db.acme.io/shop",
		"amqp://shop%3Ahunter2@cache",
		"https%253A%252F%252Fadmin%253As3cret" + "%2540db.acme.io",
		"https%3A%2F%2Fo'brien%3As3cret%40cache",
		// a URL encoded twice inside a query encoded once, its host ending at the once-level escape after it, an encoded @ in a user with its userinfo alone encoded,
		// a plain ' in the password and a URL shorter than 16 bytes
		"next=https%3A%2F%2Fapp.acme.io%2Fcb%3Fdsn%3Dredis%253A%252F%252F%253As3cret" + "%2540cache%26x%3D1",
		"q%3D%7B%22dsn%22%3A%22redis%253A%252F%252F%253As3cret" + "%2540cache%22%7D",
		"https://alice%40" + "acme.io%3As3cret" + "@db.acme.io",
		"postgres://shop%40acme-pg%3As3cret" + "@acme-pg.postgres.database.azure.com:5432/shop",
		"https%3A%2F%2Fo'brien%3As3'cret" + "%40cache",
		"https://o'brien%3As3'cret" + "@cache",
		"x://u%3Apw" + "%40h",
	} {
		if got := detect(in); got != "url-password" {
			t.Errorf("detect(%q) = %q, want url-password", in, got)
		}
	}
	for _, in := range []string{
		"https%3A%2F%2Fghcr.io%2Facme%2Fshop%3Av1" + "%40sha256%3A" + strings.Repeat("0123abcd", 8),
		"https%3a%2f%2fghcr.io%2facme%2fshop%3av1" + "%40sha256%3a0123abcd",
		"redirect_uri=https%3A%2F%2Fapp.acme.io%2Fcb&state=a%3Ab" + "%40c",
		"q=https%3A%2F%2Fapp.acme.io%3Fx%3Ay" + "%40z",
		"email=deploy" + "%40acme.io&next=https%3A%2F%2Fapp.acme.io%2Fhome",
		"grant_type=authorization_code&redirect_uri=https%3A%2F%2Fapp.acme.io%2Fcb&code=abc" + "%40def",
		"a=redis%3A%2F%2Fcache%3A6379&b=deploy" + "%40acme.io",
		"https%3A%2F%2Fu%3A%24%7BPW%7D" + "%40db.acme.internal",
		"https%3A%2F%2Fgit.acme.io%3A8443%2Facme%2Fshop.git" + "%40v1.2.3",
		"redis%3A%2F%2F%3A" + "%40cache",
		"name=a%3Ab" + "%40c",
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
		"path%3Dfile%3A%2F%2FC%3A%2Flogs%2Fshop" + "%402026-12-26.log",
		"path%253Dfile%253A%252F%252FC%253A%252Flogs%252Fshop" + "%25402026-12-26.log",
		// a reference in a URL encoded twice inside a query, or after an encoded @ in a user
		"next=https%3A%2F%2Fapp.acme.io%2Fcb%3Fdsn%3Dredis%253A%252F%252Fu%253A%2524%257BPW%257D%2540cache%26x%3D1",
		"https://alice%40" + "acme.io%3A%24%7BPW%7D" + "@db.acme.io",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
}

// check that a Windows file URI with an @ in its path never hits, its drive letter is no user and its path no password, and a one-letter user with a password still does
func TestDetectURLDrivePath(t *testing.T) {
	for _, in := range []string{
		"file:///C:/app/node_modules/" + "@acme/ui/index.js",
		"import 'file:///D:/build/shop/node_modules/" + "@types/node/index.d.ts'",
		"--require file:///C:/agent/plugins/" + "@acme/otel/register.js",
		"file:///c:/ProgramData/acme/logs/shop" + "@2026-12-26.log",
		"file:///C:/Users/ops/AppData/Local/acme/shop" + "@1.4.0/bin",
		"jar:file:///C:/m2/repository/acme/shop.jar!/a" + "@b",
		"https:///C:/x" + "@y",
		"file:///C:/Users/ops/a:b" + "@c.txt",
		"file://C:/app/node_modules/" + "@acme/ui/index.js",
	} {
		if got := detect(in); got != "" {
			t.Errorf("detect(%q) = %q, want nothing", in, got)
		}
	}
	for _, in := range []string{
		"https://u:s3cret" + "@db", "https://C:s3cret" + "@db", "file:///C:s3cret" + "@db",
		"redis://a:/s3cret" + "@db", "https://u:%2Fpw" + "@db", "postgres://u:/q8Zr+Kx2Lw0Ya9Tb==" + "@db.acme.internal:5432/shop",
	} {
		if got := detect(in); got != "url-password" {
			t.Errorf("detect(%q) = %q, want url-password", in, got)
		}
	}
}

// check that a plain URL's password holding a ' between letters or digits hits, and a quote around a URL with a reference isnt read as part of its password
func TestDetectURLPasswordApostrophe(t *testing.T) {
	for _, in := range []string{
		"postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop",
		"postgres://app:q'Z7mK'2vL9" + "@db.acme.io/shop",
		"url = 'postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop'",
		`url = "postgres://app:q'Z7mK2vL9` + `@db.acme.io/shop"`,
		"[shop]\nendpoint = postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop\n",
	} {
		if got := detect(in); got != "url-password" {
			t.Errorf("%q = %q, want url-password", in, got)
		}
	}
	for _, in := range []string{
		"a='https://u:" + "${PW}@db.acme.io',b='x@y'",
		`a="https://u:` + `${PW}@db.acme.io",b="x@y"`,
	} {
		if got := detect(in); got != "" {
			t.Errorf("%q = %q, want nothing", in, got)
		}
	}
}

// check that a URL with a password after a list of URLs passed over hits on each side of maxPassedOver and far past it, the earlier matches running on over the start of the next URL
func TestDetectURLPasswordAfterCap(t *testing.T) {
	const pw = "Zq8vN2kLp4Xr7Tw1"
	for _, n := range []int{31, 32, 33, 34, 100} {
		for _, in := range []string{
			strings.Repeat("https://u:${PW}@db.acme.io,", n) + "https://u:" + pw + "@db.acme.io",
			strings.Repeat("https://git.acme.io:8443/acme/shop.git@v1.2.3,", n) + "redis://u:" + pw + "@cache.acme.io",
			strings.Repeat("https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2C", n) + "https%3A%2F%2Fu%3A" + pw + "%40db",
			strings.Repeat("https://git.acme.io:8443/acme/shop.git,", n) + "redis://u:" + pw + "@cache.acme.io",
		} {
			if got := detect(in); got != "url-password" {
				t.Errorf("%d: %.60q = %q, want url-password", n, in, got)
			}
			if got := detect(strings.ReplaceAll(in, pw, "${PW}")); got != "" {
				t.Errorf("%d: %.60q with a reference = %q, want nothing", n, in, got)
			}
		}
	}
}

// check that a URL whose own password holds a colon then a slash hits after a list of URLs passed over and after one too long to pass over
func TestDetectURLPasswordSchemeAfterCap(t *testing.T) {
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
				if got := detect(in); got != "url-password" {
					t.Errorf("%d: %.60q = %q, want url-password", n, in, got)
				}
			}
		}
	}
}

// check that a URL encoded whole or encoded twice has its password found whatever follows its host, a comma, a stray %, a semicolon, a paren, a quote, a space or the end of the string,
// and one with a reference is still kept, a stray % keeps the value from decoding, as a plain host holding one is
func TestDetectURLPasswordHostEnds(t *testing.T) {
	for _, form := range []struct{ start, at, ref string }{
		{"x%3A%2F%2Fu%3A", "%40cache", "%24%7BPW%7D"},
		{"x%253A%252F%252Fu%253A", "%2540cache", "%2524%257BPW%257D"},
		// a URL whose userinfo alone is encoded, its @ plain or encoded, with a host and with a host and port
		{"s3://ops%3A", "@db", "%24%7BPW%7D"},
		{"s3://ops%3A", "%40db", "%24%7BPW%7D"},
		{"redis://ops%3A", "@cache:6379", "%24%7BPW%7D"},
		{"redis://ops%3A", "@10.0.0.1", "%24%7BPW%7D"},
	} {
		for _, end := range []string{",%Zfoo", ",", "%Z", "%", "%2", "%2G", ";", ")", "'", `"`, " ", "\t", ""} {
			if in := form.start + "Hunter2Hunter2" + form.at + end; Detect(in) == "" {
				t.Errorf("Detect(%q) found nothing", in)
			}
			if kept := form.start + form.ref + form.at + end; Detect(kept) != "" {
				t.Errorf("Detect(%q) = %q, want nothing", kept, Detect(kept))
			}
		}
	}
}

// strayEndInputs are URLs right after a URL whose host ends at a stray %, the next URL's scheme starting right after it, and URLs whose password starts with an @
// each holds Hunter2Hunter2 as a password, so each must be found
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

// check that a password in a URL right after one whose host ends at a stray % is found, as the end can take what starts the next URL's scheme
func TestDetectURLPasswordAfterStrayHostEnd(t *testing.T) {
	for _, in := range strayEndInputs {
		if Detect(in) == "" {
			t.Errorf("Detect(%q) found nothing", in)
		}
	}
}

// check that every pattern detectPercent searches with percentFind is in passwordPatterns as an encoded URL's pattern, so a judged match is searched again from a URL inside it
// and that a pattern outside it is searched without that, not failing, on a match longer than maxPassedLen
func TestPercentFindPatternsInTable(t *testing.T) {
	for _, re := range []*workcount.Regexp{urlPercentPassword, urlTwicePassword, urlPartPassword} {
		if p := passwordPatterns[re]; p == nil || !p.encoded {
			t.Errorf("%s isnt in passwordPatterns as an encoded URL's pattern", re)
		}
	}
	other := workcount.MustCompile(percentURL)
	long := "x%3A%2F%2Fu%3A%24%7BPW%7D" + strings.Repeat("a", maxPassedLen) + "%40db"
	if percentFind(other, long, 1) {
		t.Errorf("percentFind found a password in %q", long)
	}
	if !percentFind(other, long+"/x%3A%2F%2Fu%3AHunter2Hunter2%40db", 1) {
		t.Errorf("percentFind missed the password after a long reference")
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

// atRefInputs are URLs with an empty password and an @ in the path, like a git ref, a password that starts with an @ holds no slash, so none is found
var atRefInputs = []string{
	"git+https://ops:@github.com/acme/shop.git@v1.2.3",
	"https://user:@host/path@v1",
	"https://acme.io:@acme/shop@1.2.3",
	"https://u:@db.acme.io/x?mail=ops@example.com",
}

// check that a URL whose password is @s alone or starts with one is found, and one with an empty password and an @ in the path isnt, the collector stays broader there
func TestDetectURLPasswordAtStart(t *testing.T) {
	for _, in := range atPasswordInputs {
		if Detect(in) == "" {
			t.Errorf("Detect(%q) found nothing", in)
		}
	}
	for _, in := range atRefInputs {
		if got := Detect(in); got != "" {
			t.Errorf("Detect(%q) = %q, want nothing", in, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
