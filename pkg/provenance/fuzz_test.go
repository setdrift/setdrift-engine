// fuzzes the repository url canonicalization and the Argo CD tracking id parser

package provenance

import (
	"strings"
	"testing"
)

// check that a token in a repository url's userinfo never reaches CanonicalRepo's result
func FuzzCanonicalRepo(f *testing.F) {
	// the schemes the fuzzer picks from by n
	schemes := []string{"", "https://", "http://", "ssh://", "git+https://", "oci://"}
	// seeding the fuzzer with credentialed URLs in each form
	f.Add(uint8(1), "user", "ghp0123456789abcdef", "github.com", "foo/bar.git")
	f.Add(uint8(3), "git", "secretsecret", "gitlab.example.com:22", "a/b")
	f.Add(uint8(0), "x", "tokentoken", "bitbucket.org", "c/d/")
	f.Add(uint8(1), "u", "tokentoken", "localhost", "")
	f.Fuzz(func(t *testing.T, n uint8, user, token, host, path string) {
		scheme := schemes[int(n)%len(schemes)]
		// checking if the input couldnt make a fair test, like a short token or one that also appears in the host or path, if so its skipped
		if len(token) < 8 || strings.ContainsAny(token, "/@:") || strings.Contains(host+"/"+path, token) ||
			strings.ContainsAny(user+host, "/@") || user == "" && scheme == "" || strings.TrimSpace(user) != user || strings.TrimSpace(token) != token {
			t.Skip()
		}
		in := scheme + user + ":" + token + "@" + host + "/" + path
		// checking if the canonical URL still holds the token
		if got := CanonicalRepo(in); strings.Contains(got, token) {
			t.Fatalf("CanonicalRepo(%q) = %q: keeps the token", in, got)
		}
	})
}

// check that parsing any tracking id doesnt panic
func FuzzParseTrackingID(f *testing.F) {
	// seeding the fuzzer with well-formed and malformed tracking ids
	for _, s := range []string{"app:apps/Deployment:ns/web", "app:/ConfigMap:ns/x", ":", "a:b", "a:b:c/d/e"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { parseTrackingID(s) })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
