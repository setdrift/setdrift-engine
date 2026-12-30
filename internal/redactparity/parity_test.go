// tests that what the collector stops redacting the gatekeeper stops flagging, for a URL whose user is an account name, so a name kept in a snapshot doesnt block it
// the two detectors share no code, this package imports both to compare them

package redactparity_test

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/growth"
	"setdrift.io/setdrift-engine/internal/testnames"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// maxOtherGaps is the most realistic names in mixed case or with separators the collector keeps and the gatekeeper flags, 659 are
// they come from camel-case names the collector reads better than the gatekeeper, like GkeShopWorkerProductionStg, which predates the run-on check
const maxOtherGaps = 659

// check that for every name in the collector's corpora that it keeps as a URL's user, the gatekeeper finds no credential in the URL either
// every kept name and every lower-case name with no separator must pass, the run-on check both have, the others no more than maxOtherGaps
func TestKeptUsersPassGatekeeper(t *testing.T) {
	strict := map[string]bool{}
	for _, u := range testnames.Kept {
		strict[u] = true
	}
	users := append(append([]string{}, testnames.Kept...), testnames.Realistic(20000)...)
	kept, other := 0, 0
	// going through the users, comparing the two detectors on each URL the collector keeps
	for _, u := range users {
		url := "https://" + u + "@git.acme.io/acme/shop.git"
		// invoking CredentialKind and Detect, theyre defined in pkg/redact and internal/gatekeeper/contract
		if redact.CredentialKind(url) != "" {
			continue
		}
		kept++
		rule := contract.Detect(url)
		if rule == "" {
			continue
		}
		// checking if its a kept name or lower case with no separator, if so the gatekeeper must keep it too
		if strict[u] || (strings.ToLower(u) == u && !strings.ContainsAny(u, "-_.~")) {
			t.Errorf("collector keeps %q but the gatekeeper flags it as %s", u, rule)
			continue
		}
		other++
	}
	t.Logf("parity: %d of %d users kept by the collector, %d others flagged by the gatekeeper", kept, len(users), other)
	if other > maxOtherGaps {
		t.Errorf("the gatekeeper flags %d names the collector keeps, want at most %d", other, maxOtherGaps)
	}
}

// slashForms are the slashes after a scheme each way both detectors take them, escaped as JSON text writes them or encoded, as one URL inside another URL's query, a JSON string or HTML writes them
var slashForms = []string{`\/`, `\\/`, `\\\\\\\/`, `%2F`, `%2f`, `\u002f`, `\\u002f`, `\x2f`, `&#x2F;`, `&#47;`}

// check that a URL whose slashes are escaped or encoded is judged by the gatekeeper as its plain form is, wherever the collector keeps it, so encoding opens no gap
// and that a password or a token as the user, in each form, is found by both
func TestEncodedSlashesParity(t *testing.T) {
	users := append(append([]string{}, testnames.Kept...), testnames.Realistic(2000)...)
	for _, sl := range slashForms {
		// going through the users, comparing the gatekeeper on each URL the collector keeps with the same URL's plain form
		for _, u := range users {
			url := "https:" + sl + sl + u + "@git.acme.io" + sl + "acme" + sl + "shop.git"
			// invoking CredentialKind and Detect, theyre defined in pkg/redact and internal/gatekeeper/contract
			if redact.CredentialKind(url) != "" {
				continue
			}
			if got, plain := contract.Detect(url), contract.Detect("https://"+u+"@git.acme.io/acme/shop.git"); got != plain {
				t.Errorf("with %s the collector keeps %q, the gatekeeper gives %q, %q for its plain form", sl, u, got, plain)
			}
		}
		for _, in := range []string{
			"https:" + sl + sl + "u:pw" + "@git.acme.io" + sl + "acme",
			"https:" + sl + sl + "k3x9q2m7v4p8z5r1t6w0" + "q7m2x9kd4tz8w1pr" + "@git.acme.io" + sl + "acme",
		} {
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
	}
}

// check that both detectors find a random Azure DevOps PAT shape, 52 lower-case base32 characters, as a URL's user with its slashes plain or encoded
// and judge a 52-character lower-case name or hash alike, so the PAT rule flags nothing the collector keeps
func TestAdoPATParity(t *testing.T) {
	const base32 = "abcdefghijklmnopqrstuvwxyz234567"
	r := rand.New(rand.NewPCG(5, 6))
	// going through random PATs, each in every slash form
	for range 2000 {
		b := make([]byte, 52)
		for j := range b {
			b[j] = base32[r.IntN(len(base32))]
		}
		for _, sl := range append([]string{"/"}, slashForms...) {
			in := "https:" + sl + sl + string(b) + "@dev.azure.com" + sl + "acme" + sl + "shop"
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
	}
	// lower-case names run together to 52 characters, and hashes cut to 52, in the base32 alphabet or not
	var names []string
	for _, u := range testnames.Realistic(20000) {
		if u = strings.ToLower(userSeparator.Replace(u)); len(u) >= 26 {
			names = append(names, (u + u)[:52])
		}
	}
	names = append(names, strings.Repeat("0123abcd", 7)[:52], strings.Repeat("shop2024", 7)[:52], strings.Repeat("abcdefghijklmnopqrstuvwxyz234567", 2)[:52])
	for _, u := range names {
		in := "https://" + u + "@git.acme.io/acme/shop.git"
		if c, g := redact.CredentialKind(in) != "", contract.Detect(in) != ""; g && !c {
			t.Errorf("%q: the gatekeeper flags it, the collector keeps it", in)
		}
	}
}

// userSeparator drops the separators from a name
var userSeparator = strings.NewReplacer("-", "", "_", "", ".", "", "~", "")

// check that both detectors keep a URL with encoded slashes whose user would run past its host, and both find a credential beside one
func TestPastHostParity(t *testing.T) {
	pat := "k3x9q2m7v4p8z5r1t6w0" + "q7m2x9kd4tz8w1pr"
	for _, in := range []string{
		"redirect_uri=https:%2F%2Fapp.acme.io%2Fcb&state=a:b@c",
		"https:%2F%2Fghcr.io%2Facme%2Fshop:v1.2.3@sha256:0123abcd",
		"https:%2F%2Fdocker.io%2Flibrary%2Facme-shop:1.4@sha256:" + strings.Repeat("0123abcd", 8),
		`{"u":"https:\u002f\u002fghcr.io\u002facme\u002fshop:v1@sha256:0123"}`,
		"https:&#x2F;&#x2F;" + pat + ":8443&#x2F;acme" + "@git.acme.io&#x2F;acme",
		"https:%2F%2F%2Fghcr.io%2Facme%2Fshop:v1.2.3@sha256:0123abcd",
		"https:///ghcr.io/acme/shop:v1.2.3@sha256:0123abcd",
	} {
		if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
		}
	}
	for _, in := range []string{
		"https:%2F%2Fadmin:s3cret" + "@db.acme.internal",
		"https:%2F%2Fa.io%2Fcb&next=https:%2F%2Fu:s3cretpw" + "@git.acme.io",
		"https:%2F%2Fdeploy:s3cret%252Fpass" + "@git.acme.io%2Facme",
		"https:%2F%2Fu%252Fx:s3cretpw" + "@git.acme.io%2Facme",
		`https:\\u002f\\u002fu\u002fx:s3cretpw` + `@git.acme.io`,
		"https:%2F%2F" + pat + "@dev.azure.com%2Facme&next=https:%2F%2Fghcr.io%2Facme:v1@x",
		"redirect_uri=https:%2F%2Fapp.acme.io%2Fcb&state=a:b@c&x=https:%2F%2Fgit.acme.io:8443%2Facme%2Fshop.git@v1.2.3&next=redis:%2F%2Fsvc-acme:s3cret" + "@db.acme.internal",
		"https://git.acme.io:8443/acme/shop.git@v1.2.3,redis://svc-acme:s3cret" + "@db.acme.internal",
		"https:%2F%2Fgit.acme.io:8443%2Facme%2Fshop.git@v1.2.3;amqp:&#x2F;&#x2F;deploy:s3cret" + "@db.acme.internal",
		"https:%2F%2F%2Fadmin:s3cret" + "@db.acme.internal",
		"https:%2F%2F%2F%2Fadmin:s3cret" + "@db.acme.internal",
		"https:///admin:s3cret" + "@db.acme.internal",
		"redis:\\/\\/\\/svc-acme:s3cret" + "@db.acme.internal",
	} {
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
		}
	}
}

// check that both detectors find a password after an empty user, however short the string, with the scheme's slashes in each form, and both keep the shapes beside it that hold none
func TestEmptyUserParity(t *testing.T) {
	for _, sl := range append([]string{"/"}, slashForms...) {
		for _, in := range []string{
			"s3:" + sl + sl + ":pw" + "@redis",
			"redis:" + sl + sl + ":s3cret" + "@cache.acme.internal:6379",
			"a:" + sl + sl + ":pw" + "@b",
			"x:" + sl + sl + ":pw" + "@cache.acme.internal",
			"x:" + sl + sl + "u:pw" + "@cache.acme.internal",
		} {
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
	}
	for _, in := range []string{
		"redis://:" + "@cache",
		"redis://:" + "@cache.acme.internal:6379",
		"redis://:6379/0" + "@cache",
		"cache:6379" + "@acme.internal",
		"git" + "@github.com:acme/shop",
		"redis://:${PW}" + "@cache",
		`C://Users/acme/shop`,
		`C://Users/acme` + "@shop",
		`C:\\Users\\acme` + "@shop",
		"see C://acme/shop or D://acme" + "@shop.io for the files",
		"x://deploy" + "@cache.acme.internal",
		"x://:" + "@cache",
	} {
		if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
		}
	}
}

// check that both detectors take a bare variable as a URL's password for a value and find a password with no host after its @, and both keep a complete reference
func TestBareVariableNoHostParity(t *testing.T) {
	for _, sl := range append([]string{"/"}, slashForms...) {
		for _, in := range []string{
			"z:" + sl + sl + "u:$PW" + "@cache.acme.internal:6379",
			"redis:" + sl + sl + ":$PW" + "@cache",
			"a:" + sl + sl + ":pw" + "@",
			"a:" + sl + sl + ":p" + "@ x",
			"a:" + sl + sl + ":p" + "@/x",
		} {
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
		for _, in := range []string{
			"z:" + sl + sl + "u:${PW}" + "@cache.acme.internal:6379",
			"z:" + sl + sl + "u:$(PW)" + "@cache.acme.internal:6379",
			"z:" + sl + sl + "u:${A}$B" + "@cache",
			"a:" + sl + sl + ":${PW}" + "@",
		} {
			if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
	}
}

// check that both detectors find a password in a URL encoded whole, as encodeURIComponent writes it, in either case and after an empty user, and both keep the shapes beside it that hold none
func TestPercentEncodedParity(t *testing.T) {
	for _, in := range []string{
		"https%3A%2F%2Fadmin%3As3cret" + "%40db.acme.internal",
		"https%3a%2f%2fadmin%3as3cret" + "%40db.acme.internal",
		"redis%3A%2F%2F%3As3cret" + "%40cache",
		"next=postgres%3A%2F%2Fshop%3As3cret%2540x" + "%40db.acme.internal%3A5432%2Fshop&x=1",
		"https%3A%2F%2Fadmin%3Ap%40ss" + "%40db.acme.internal%2Fshop",
		"callback=https%3A%2F%2Fa.io%2Fcb&dsn=redis%3A%2F%2F%3As3cret" + "%40cache",
		"rate=100%&dsn=redis%3A%2F%2F%3As3cret" + "%40cache",
		"https%3A%2F%2Fadmin%3A100%ZZcret" + "%40db.acme.internal",
		"https%3A%2F%2Fadmin%3As3c@ret" + "%40db.acme.internal",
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
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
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
		if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
		}
	}
}

// check that both detectors find a URL with a password after many with a reference, the collector checks every match as the gatekeeper does
// and that the gatekeeper finds nothing in what the collector gives back, so a value with more than 32 kept references isnt blocked
func TestAfterManyReferencesParity(t *testing.T) {
	for _, c := range []struct{ kept, bad, sep string }{
		{"https://u:${PW}@db.acme.io", "https://u:s3cret" + "@db.acme.io", " "},
		{"https://u%3A%24%7BPW%7D" + "@db.acme.io", "https://u%3As3cret" + "@db.acme.io", " "},
		{"https%3A%2F%2Fu%3A%24%7BPW%7D%40db.acme.io", "https%3A%2F%2Fu%3As3cret" + "%40db.acme.io", "&"},
		{"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db.acme.io", "https%253A%252F%252Fu%253As3cret" + "%2540db.acme.io", "&"},
		{"https://u:${PW}@db.acme.io", "https%3A//u:s3cret" + "@db.acme.io", " "},
		{"https%3A//u:${PW}@db.acme.io", "https://u:s3cret" + "%40db.acme.io", " "},
	} {
		for _, n := range []int{31, 32, 33, 100} {
			in := strings.Repeat(c.kept+c.sep, n) + c.bad
			// invoking Values, its defined in pkg/redact
			out, _ := redact.Values(map[string]any{"v": in})
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%s after %d references: collector %q, gatekeeper %q, want both to find it", c.bad, n, redact.CredentialKind(in), contract.Detect(in))
			}
			if got := contract.Detect(out.(map[string]any)["v"].(string)); got != "" {
				t.Errorf("%s after %d references: the gatekeeper flags the redacted value as %s", c.bad, n, got)
			}
		}
	}
	// a URL as short as a gatekeeper's quick check skips, with its @ encoded
	for _, in := range []string{"x://u%3Apw" + "%40h", "s3://%3Ap" + "%40c"} {
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
		}
	}
}

// check that both detectors find a URL with a password after one with a reference in a list, whose host runs on to it, and a token as an scp-form user after 40 account names
// and that the gatekeeper finds nothing in what the collector gives back
func TestListedAfterReferenceParity(t *testing.T) {
	scp := ""
	for i := range 40 {
		scp += fmt.Sprintf("deploy-bot-production-%02d@github.com:acme/shop.git ", i)
	}
	for _, in := range []string{
		"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db%252Chttps%253A%252F%252Fu%253As3cret" + "%2540db",
		"https%253A%252F%252Fu%253A%2524%257BPW%257D%2540db%252Chttps%253A%252F%252Fu%253As3cret" + "%2540db 100%",
		"https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3As3cret" + "%40db",
		"https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2Chttps%3A%2F%2Fu%3As3cret" + "%40db 100%",
		"https://x%3A${PW}@db,https://y%3As3cret" + "@db",
		"https://x%3A${PW}@db,https://y%3As3cret" + "@db 100%",
		"https://x%3A${PW}@db,https://y%3As3cret" + "@db %ZZ",
		scp + "0123456789abcdef0123456789abcdef01234567" + "@github.com:acme/shop.git",
	} {
		// invoking Values, its defined in pkg/redact
		out, _ := redact.Values(map[string]any{"v": in})
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
		}
		if got := contract.Detect(out.(map[string]any)["v"].(string)); got != "" {
			t.Errorf("%q: the gatekeeper flags the redacted value as %s", in, got)
		}
	}
}

// check that both detectors find a password in a URL encoded in part, the @ alone, the scheme's colon alone, or some of the colons, slashes and @ but not all,
// that the gatekeeper finds none once the collector has redacted it, and that both keep the shapes beside it that hold none
func TestPartlyEncodedParity(t *testing.T) {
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
		// a URL whose userinfo alone is encoded with its host ending at a stray %
		"s3://ops%3As3cret" + "@db%",
		"s3://ops%3As3cret" + "@db%Z",
		"s3://ops%3As3cret" + "@db,%Zfoo",
		"s3://ops%3As3cret" + "@10.0.0.1%2",
		"redis://ops%3As3cret" + "@cache:6379%",
	} {
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
		}
		out, _ := redact.Values(map[string]any{"url": in})
		if got := out.(map[string]any)["url"].(string); contract.Detect(got) != "" {
			t.Errorf("%q: redacted to %q, which the gatekeeper still flags", in, got)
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
		// a Windows drive's file URL whose host ends at a stray %
		"file%3A%2F%2FC%3A%2Fx%40y%Z",
		"file%3A/%2FC:%2fx%40y,%Zx",
	} {
		if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
		}
	}
}

// check that both detectors find a password in a URL with each of its scheme's colon, two slashes, userinfo's colon and @ plain or encoded, all 32 ways,
// with the hex of each escape in upper case, lower case or mixed, and that the gatekeeper finds none once the collector has redacted it
func TestPartlyEncodedCombinationsParity(t *testing.T) {
	for _, hex := range []struct{ colon, slash, other string }{{"%3A", "%2F", "%3a"}, {"%3a", "%2f", "%3A"}, {"%3A", "%2f", "%3a"}} {
		for mask := range 32 {
			// picking each delimiter plain or encoded, the userinfo's colon in the other case when the hex is mixed
			pick := func(bit int, plain, enc string) string {
				if mask&(1<<bit) != 0 {
					return enc
				}
				return plain
			}
			// each with its host ending the value, at a stray %, at a % then a letter, at a comma then one and at a % then one hex digit
			for _, end := range []string{"", "%", "%Z", ",%Zfoo", "%2"} {
				in := "https" + pick(0, ":", hex.colon) + pick(1, "/", hex.slash) + pick(2, "/", hex.slash) + "admin" + pick(3, ":", hex.other) + "s3cret" + pick(4, "@", "%40") + "db.acme.io" + end
				if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
					t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
				}
				out, _ := redact.Values(map[string]any{"url": in})
				if got := out.(map[string]any)["url"].(string); strings.Contains(got, "s3cret") || contract.Detect(got) != "" {
					t.Errorf("%q: redacted to %q, want the password gone and nothing the gatekeeper flags", in, got)
				}
			}
		}
	}
}

// check that both detectors find a URL encoded in part with a password after a plain one with a reference in a list, whose host runs on over the separator to it
// and that the gatekeeper finds nothing in what the collector gives back
func TestPartListedAfterReferenceParity(t *testing.T) {
	for _, sep := range []string{",", ";", "|", "%2C"} {
		for _, port := range []string{"", ":5432"} {
			for _, tail := range []string{"", " 100%", " %ZZ"} {
				in := "https://u:${PW}@db" + port + sep + "https://x%3As3cret" + "@db" + port + tail
				// invoking Values, its defined in pkg/redact
				out, _ := redact.Values(map[string]any{"v": in})
				if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
					t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
				}
				if got := out.(map[string]any)["v"].(string); strings.Contains(got, "s3cret") || contract.Detect(got) != "" {
					t.Errorf("%q: redacted to %q, want the password gone and nothing the gatekeeper flags", in, got)
				}
			}
		}
	}
}

// check that both detectors keep an scp-form address that starts where the last ended, the start of the value counts only at its start
func TestScpMidValueParity(t *testing.T) {
	for _, in := range []string{
		"deploy-bot-production-xx" + "@git.acme.io:k3x9q2m7v4p8z5r1t6w0q7m2x9kd4tz8w1pr" + "@github.com:acme/shop.git",
		"x deploy-bot-production-xx" + "@git.acme.io:k3x9q2m7v4p8z5r1t6w0q7m2x9kd4tz8w1pr" + "@github.com:acme/shop.git",
	} {
		// invoking CredentialKind, its defined in pkg/redact
		if c, g := redact.CredentialKind(in), contract.Detect(in); c != "" || g != "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, c, g)
		}
	}
}

// check that both detectors keep a Windows file URI with an @ in its path, with the slashes in each form, and both find a one-letter user with a password
func TestDrivePathParity(t *testing.T) {
	for _, sl := range append([]string{"/"}, slashForms...) {
		for _, in := range []string{
			"file:" + sl + sl + sl + "C:" + sl + "app" + sl + "node_modules" + sl + "@acme" + sl + "ui",
			"file:" + sl + sl + sl + "c:" + sl + "logs" + sl + "shop" + "@2026-12-26.log",
			"file:" + sl + sl + sl + "C:" + sl + "Users" + sl + "ops" + sl + "a:b" + "@c.txt",
			"https:" + sl + sl + sl + "C:" + sl + "x" + "@y",
			"file:" + sl + sl + "C:" + sl + "app" + sl + "@acme" + sl + "ui",
		} {
			if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
		for _, in := range []string{
			"https:" + sl + sl + "u:s3cret" + "@db.acme.internal",
			"redis:" + sl + sl + "a:" + sl + "s3cret" + "@db",
			"https:" + sl + sl + "u:" + sl + "pw" + "@db",
			"postgres:" + sl + sl + "u:" + sl + "q8Zr+Kx2Lw0Ya9Tb==" + "@db.acme.internal:5432" + sl + "shop",
		} {
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
	}
}

// check that both detectors keep a URL whose password is a reference the collector takes, like $secrets.pg, $env:PGPASSWORD, $__file{/run/pw}, or one cut short, like $((1+2)) or ${PW
func TestReferencePasswordParity(t *testing.T) {
	for _, pw := range []string{"$((1+2))", "$secrets.pg", "$env:PGPASSWORD", "$__file{/run/pw}", "${PW", "$(cat", "{{.pw"} {
		for _, in := range []string{
			"postgres://app:" + pw + "@db",
			"amqp://guest:" + pw + "@ ",
			"s3://k:" + pw + "@/bucket",
			"redis-cli -u redis://:" + pw + "@redis:6379",
			"psql \"postgresql://app:" + pw + "@db/shop\"",
			"  - postgres://app:" + pw + "@$DB_HOST/shop",
		} {
			if redact.CredentialKind(in) != "" || contract.Detect(in) != "" {
				t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", in, redact.CredentialKind(in), contract.Detect(in))
			}
		}
	}
}

// check that both detectors find a plain URL's password holding a ', and the gatekeeper finds nothing in what the collector gives back
func TestURLPasswordApostropheParity(t *testing.T) {
	for _, in := range []string{
		"postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop",
		"url = 'postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop'",
		`url = "postgres://app:q'Z7mK2vL9` + `@db.acme.io/shop"`,
		"[shop]\nendpoint = postgres://app:q'Z7mK2vL9" + "@db.acme.io/shop\n",
	} {
		// invoking Values, its defined in pkg/redact
		out, _ := redact.Values(map[string]any{"v": in})
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
		}
		if got := out.(map[string]any)["v"].(string); strings.Contains(got, "Z7mK") || contract.Detect(got) != "" {
			t.Errorf("%q: redacted to %q, want the password gone and nothing the gatekeeper flags", in, got)
		}
	}
	// a URL in quotes with a reference, then a quoted field with an @, neither finds one
	for _, in := range []string{"a='https://u:" + "${PW}@db.acme.io',b='x@y'", `a="https://u:` + `${PW}@db.acme.io",b="x@y"`} {
		if c, g := redact.CredentialKind(in), contract.Detect(in); c != "" || g != "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want neither to find one", in, c, g)
		}
	}
}

// check that both detectors find a URL with a password after a list of URLs passed over, on each side of the 32 they pass over and far past it,
// the earlier matches running on over the start of the next URL, and that the gatekeeper finds nothing in what the collector gives back
func TestURLPasswordAfterCapParity(t *testing.T) {
	const pw = "Zq8vN2kLp4Xr7Tw1"
	for _, n := range []int{31, 32, 33, 34, 100} {
		for _, in := range []string{
			strings.Repeat("https://u:${PW}@db.acme.io,", n) + "https://u:" + pw + "@db.acme.io",
			strings.Repeat("https://git.acme.io:8443/acme/shop.git@v1.2.3,", n) + "redis://u:" + pw + "@cache.acme.io",
			strings.Repeat("https%3A%2F%2Fu%3A%24%7BPW%7D%40db%2C", n) + "https%3A%2F%2Fu%3A" + pw + "%40db",
			strings.Repeat("https://git.acme.io:8443/acme/shop.git,", n) + "redis://u:" + pw + "@cache.acme.io",
			// a password that starts with an @, the judged match ends inside it
			strings.Repeat("https://git.acme.io:8443/acme/shop.git,", n) + "redis://u:@" + pw + "@cache.acme.io",
		} {
			// invoking Values, its defined in pkg/redact
			out, _ := redact.Values(map[string]any{"v": in})
			if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
				t.Errorf("%d: %.60q: collector %q, gatekeeper %q, want both to find it", n, in, redact.CredentialKind(in), contract.Detect(in))
			}
			if got := out.(map[string]any)["v"].(string); strings.Contains(got, pw) || contract.Detect(got) != "" {
				t.Errorf("%d: %.60q: want the password gone and nothing the gatekeeper flags", n, in)
			}
			// a password of an @ then a reference, like @${PW}, is a value to both, so the one that starts with an @ isnt checked with one
			ref := strings.ReplaceAll(in, pw, "${PW}")
			if c, g := redact.CredentialKind(ref), contract.Detect(ref); !strings.Contains(in, ":@") && (c != "" || g != "") {
				t.Errorf("%d: %.60q with a reference: collector %q, gatekeeper %q, want neither to find one", n, in, c, g)
			}
		}
	}
}

// check that both detectors find a URL whose own password holds a colon then a slash after a list of URLs passed over and after one too long to pass over,
// and that the gatekeeper finds nothing in what the collector gives back
func TestURLPasswordSchemeAfterCapParity(t *testing.T) {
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
				// invoking Values, its defined in pkg/redact
				out, _ := redact.Values(map[string]any{"v": in})
				if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
					t.Errorf("%d: %.60q: collector %q, gatekeeper %q, want both to find it", n, in, redact.CredentialKind(in), contract.Detect(in))
				}
				if got := out.(map[string]any)["v"].(string); strings.Contains(got, "N2kLp4X") || contract.Detect(got) != "" {
					t.Errorf("%d: %.60q: want the password gone and nothing the gatekeeper flags", n, in)
				}
			}
		}
	}
}

// check that both detectors find a password in a URL encoded twice whose host runs into a comma and a stray %, and both keep the same URL with a reference
func TestTwiceEncodedHostEndParity(t *testing.T) {
	in := "x%253A%252F%252Fu%253AHunter2Hunter2" + "%2540cache,%Zfoo"
	if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
		t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
	}
	kept := "x%253A%252F%252Fu%253A%2524%257BPW%257D" + "%2540cache,%Zfoo"
	if redact.CredentialKind(kept) != "" || contract.Detect(kept) != "" {
		t.Errorf("%q: collector %q, gatekeeper %q, want both to keep it", kept, redact.CredentialKind(kept), contract.Detect(kept))
	}
}

// strayEndInputs are URLs right after a URL whose host ends at a stray %, the next URL's scheme starting right after it, and URLs whose password starts with an @
// each holds Hunter2Hunter2 as a password, so both must find it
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

// check that both detectors find a password in a URL right after a reference URL whose host ends at a stray %
func TestStrayHostEndParity(t *testing.T) {
	for _, in := range strayEndInputs {
		// invoking CredentialKind and Detect, theyre defined in pkg/redact and internal/gatekeeper/contract
		if c, g := redact.CredentialKind(in), contract.Detect(in); c == "" || g == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, c, g)
		}
	}
}

// check that both detectors judge a value of 1 MB and one of 8 MB made of stray %s, %25s or URLs whose host ends at one, over and over, in linear time
// 8 times longer takes about 8 times as long in linear time and 64 times in quadratic time, so a ratio over 24 fails, between the two
func TestStrayHostEndLinear(t *testing.T) {
	const small, large, maxRatio = 1 << 20, 8 << 20, 24.0
	twiceRef := "redis%253A%252F%252F%253A%2524%257BPW%257D%2540cache"
	// judge times both detectors on a value of n bytes of unit, the fastest of runs
	judge := func(unit string, n, runs int) time.Duration {
		v := strings.Repeat(unit, n/len(unit))
		// invoking growth.PerCall for the CPU time a call takes, not the wall clock, so a loaded machine doesnt fail it, its defined in internal/growth/growth.go
		return growth.PerCall(func() {
			redact.CredentialKind(v)
			contract.Detect(v)
		}, runs)
	}
	// checking if its a short run or one with the race detector, if so the 8 MB values are skipped, the race detector's timings measure it, not the detectors
	if testing.Short() || raceOn {
		t.Skip("8 MB values take seconds, and longer with the race detector")
	}
	for _, unit := range []string{"%Z", "%25Z", strayRef + "%Fs", twiceRef + "%25Fs", "x%3A%2F%2Fu%3A%Z%40db%Z"} {
		base := max(judge(unit, small, 3), time.Microsecond)
		took := judge(unit, large, 1)
		ratio := float64(took) / float64(base)
		t.Logf("%q: 1 MB %.1fms, 8 MB %.1fms, ratio %.1f", unit, base.Seconds()*1000, took.Seconds()*1000, ratio)
		if ratio > maxRatio {
			t.Errorf("%q took %.1f times as long at 8 MB as at 1 MB, linear is about 8, the limit %.0f", unit, ratio, maxRatio)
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

// atRefInputs are URLs with an empty password and an @ in the path, like a git ref, the gatekeeper finds none, the collector stays broader and redacts them
var atRefInputs = []string{
	"git+https://ops:@github.com/acme/shop.git@v1.2.3",
	"https://user:@host/path@v1",
	"https://acme.io:@acme/shop@1.2.3",
	"https://u:@db.acme.io/x?mail=ops@example.com",
}

// check that both detectors find a URL whose password is @s alone or starts with one, the gatekeeper finds nothing in what the collector gives back,
// and in a URL with an empty password and an @ in the path the gatekeeper finds nothing, before or after the collector
func TestURLPasswordAtStartParity(t *testing.T) {
	for _, in := range atPasswordInputs {
		// invoking CredentialKind, Detect and Values, theyre defined in pkg/redact and internal/gatekeeper/contract
		if c, g := redact.CredentialKind(in), contract.Detect(in); c == "" || g == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, c, g)
		}
		out, _ := redact.Values(map[string]any{"v": in})
		if got := out.(map[string]any)["v"].(string); contract.Detect(got) != "" {
			t.Errorf("%q: redacted to %q, which the gatekeeper flags", in, got)
		}
	}
	for _, in := range atRefInputs {
		if g := contract.Detect(in); g != "" {
			t.Errorf("%q: gatekeeper %q, want nothing", in, g)
		}
		out, _ := redact.Values(map[string]any{"v": in})
		if got := out.(map[string]any)["v"].(string); contract.Detect(got) != "" {
			t.Errorf("%q: redacted to %q, which the gatekeeper flags", in, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
