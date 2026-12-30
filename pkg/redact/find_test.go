// tests the edges of finding a quoted value after a secret word, its length, the name before the word and a colon before the name

package redact

import (
	"strings"
	"testing"
)

// check that a value longer than whats read after a name is replaced whole, and that a word after a colon isnt a name unless more of the name comes before the secret word, the passwords are fake
func TestFindTyped(t *testing.T) {
	long := strings.Repeat("Zq8xW2vLr5Tn9Kp3", 100) + "endOfIt"
	for _, in := range []string{`password: str = "` + long + `"`, `password: str = "` + long, `token = b"` + long + `"`} {
		if got := scrub("a = 1\n" + in); strings.Contains(got, "endOfIt") {
			t.Errorf("the end of a long value stays: %q", got[max(0, len(got)-80):])
		}
	}
	const pw = "Zq8xW2vLr5Tn9Kp3"
	for in, want := range map[string]bool{
		`arn:aws:secret: str = "` + pw + `"`:         false,
		`x:db_password: str = "` + pw + `"`:          true,
		`passwordtoken: str = "` + pw + `"`:          true,
		`a = 1 PWD: str = "` + pw + `"`:              true,
		`access_key: str = "` + pw + `"`:             true,
		`pwd: str = "abcd", pwd: str = "` + pw + `"`: true,
		// an earlier parameter's default means its no signature
		`def f(a=1, password: SecretStr)`: true,
		// a quoted value is a literal even where it reads as a lookup after a declaration
		`let password = "Zq8xKp3[12]"`: true,
		// the whole name is read, so one known to hold no secret is ruled out
		`initial_cluster_token: str = "shop-etcd-cluster"`: false,
	} {
		if got := CredentialKind(in) != ""; got != want {
			t.Errorf("CredentialKind(%q) found %v, want %v", in, got, want)
		}
	}
}

// check that what's replaced is the value itself, all of it, not its type, the passwords are fake
func TestTypedSpan(t *testing.T) {
	const pw = "Zq8xW2vLr5Tn9Kp3"
	long := strings.Repeat(pw, 100)
	ins := map[string]string{`password: str = "` + long + `"`: long, `password: ""` + pw + `""`: pw, `password: b"` + pw + `"`: pw, `password: \"` + pw + `\`: pw + `\`}
	for _, typ := range []string{"SecretStr", "String?", "Optional[str]", "str | None", "string[]", "&'a mut str", "Map<string, List<string>>"} {
		ins["password: "+typ+` = "`+pw+`"`] = pw
	}
	for in, want := range ins {
		// invoking matchSpan for where the first credential is, its defined in patterns.go
		why, start, end := matchSpan(currentSet, in)
		if why == "" || in[start:end] != want {
			t.Errorf("matchSpan(%.40q) = %q, %d bytes %.80q, want %d", in, why, end-start, in[start:end], len(want))
		}
	}
	// with the limit used up by signatures, the first one's type is what's reported
	in := "def f(password: FirstType)\n" + strings.Repeat("def f(password: SecretStr)\n", 31)
	if why, start, end := matchSpan(currentSet, in); why == "" || in[start:end] != "FirstType)" {
		t.Errorf("matchSpan of 32 signatures = %q %q, want the first type", why, in[start:end])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
