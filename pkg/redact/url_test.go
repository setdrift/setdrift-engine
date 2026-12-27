// tests that a URL copied into the snapshot loses any credential, and a release's chart home page and sources with it

package redact

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

// check CleanURL drops the userinfo first, then the query and fragment, and refuses what still isnt safe
func TestCleanURL(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{"clean kept", "https://charts.example.com/acme", "https://charts.example.com/acme", true},
		{"user and token", "https://deploy:tok3n-value@charts.example.com/acme", "https://charts.example.com/acme", true},
		{"token alone", "https://tok3n-value@charts.example.com", "https://charts.example.com", true},
		{"two @ in the userinfo", "https://a@b:tok3n@charts.example.com/x", "https://charts.example.com/x", true},
		{"? and # in the password", "https://deploy:t?k#n@charts.example.com/acme", "https://charts.example.com/acme", true},
		{"query", "https://charts.example.com/acme?token=abcdef123456", "https://charts.example.com/acme", true},
		{"fragment", "https://charts.example.com/acme#readme", "https://charts.example.com/acme", true},
		{"no scheme", "github.com/acme/shop", "github.com/acme/shop", true},
		{"empty", "", "", true},
		{"slash in the password", "https://deploy:pa/ss@charts.example.com", "", false},
		{"bad port", "https://charts.example.com:bad port", "", false},
		{"slash then ? in the password", "https://u:1234/ab?cd@github.com/acme/shop", "", false},
		{"slash then # in the password, no scheme", "u:pass/x#y@github.com/acme/shop", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// invoking CleanURL, its defined in url.go
			got, ok := CleanURL(c.in)
			if got != c.want || ok != c.ok {
				t.Errorf("CleanURL(%q) = %q, %v, want %q, %v", c.in, got, ok, c.want, c.ok)
			}
		})
	}
}

// check ShownURL prints a URL without its credential, and a phrase in place of one CleanURL drops
func TestShownURL(t *testing.T) {
	cases := map[string]string{
		"https://deploy:tok3n-value@github.com/acme/shop//base?ref=v1": "https://github.com/acme/shop//base",
		"https://github.com/acme/shop//base?token=abcdef123456":        "https://github.com/acme/shop//base",
		"git::https://deploy:tok3n-value@gitlab.com/acme/shop.git":     "git::https://gitlab.com/acme/shop.git",
		"https://deploy:pa/ss@github.com/acme/shop":                    hiddenURL,
		"github.com/acme/shop/base":                                    "github.com/acme/shop/base",
		"deploy\uFF20github.com/acme/shop":                             hiddenURL,
		"https://github.com/acme/shop\uFF20main":                       hiddenURL,
		"user%3Apassw0rd%40github.com/acme/shop":                       hiddenURL,
		"deploy\uFE6Bgithub.com/acme/shop":                             hiddenURL,
		"https://c.acme.io?ref=a%3Ab":                                  "https://c.acme.io",
		"c.acme.io#a%40b":                                              "c.acme.io",
		"https://user%3apassw0rd%40github.com/acme/shop":               hiddenURL,
		"https://github.com/acme/shop/blob/a%3Ab":                      "https://github.com/acme/shop/blob/a%3Ab",
		"user%253Apassw0rd%2540github.com/acme/shop":                   hiddenURL,
		"https://github.com/acme/shop%2540main":                        "https://github.com/acme/shop%2540main",
		// an IPv6 zone, escaped as %25, is dropped too since its host part holds a %, it only hides more
		"https://[fe80::1%25en0]:6443": hiddenURL,
	}
	for in, want := range cases {
		// invoking ShownURL, its defined in url.go
		if got := ShownURL(in); got != want {
			t.Errorf("ShownURL(%q) = %q, want %q", in, got, want)
		}
	}
}

// check ShownURL keeps a URL's host and the shape of its path, with each part that reads as a credential replaced and any ;params dropped
func TestShownURLPath(t *testing.T) {
	// clearly fake values, put together so no scanner takes the source for a real one
	var (
		ghToken = "ghp_" + strings.Repeat("A1b2C3", 6)
		ghPAT   = "github_pat_" + strings.Repeat("Ab3dEf5h", 3) + "_" + strings.Repeat("Ij7lMn9pQr1t", 5)
		awsKey  = "AKIA" + "Q3XK7ZP2M4WD9TRB"
		jwt     = "eyJ" + "hbGciOiJIUzI1NiJ9" + ".eyJ" + "zdWIiOiJzaG9wIn0" + "." + "Zm9vYmFyYmF6cXV4ZmFrZXNpZw"
		random  = "Q9x2LmN8vB4tR7yK1wZ3pH6jD0fS5aE2"
		short   = "s3cr3t-value"
		ph      = Placeholder
		tok     = "q7Zr2Lx9Wv" + "4Kp8Nt3Bm6"
	)
	cases := []struct{ name, in, want string }{
		{"GitHub token", "https://example.com/" + ghToken + "/a.yaml", "https://example.com/" + ph + "/a.yaml"},
		{"GitHub fine-grained token", "https://raw.example.com/acme/" + ghPAT + "/shop.yaml", "https://raw.example.com/acme/" + ph + "/shop.yaml"},
		{"AWS access key", "https://example.com/keys/" + awsKey + "/base", "https://example.com/keys/" + ph + "/base"},
		{"JWT", "https://example.com/session/" + jwt + "/a.yaml", "https://example.com/session/" + ph + "/a.yaml"},
		{"long random part", "https://bucket.example.com/acme/" + random + "/shop.tgz", "https://bucket.example.com/acme/" + ph + "/shop.tgz"},
		{"escaped random part", "https://example.com/acme/%51" + random[1:] + "/a.yaml", "https://example.com/acme/" + ph + "/a.yaml"},
		{"after a token part", "https://example.com/token/" + short + "/a.yaml", "https://example.com/token/" + ph + "/a.yaml"},
		{"token assigned in the path", "https://example.com/acme/token=" + short + "/a.yaml", "https://example.com/acme/" + ph + "/a.yaml"},
		{"matrix param", "https://example.com/a.yaml;" + short, "https://example.com/a.yaml"},
		{"matrix param mid path", "https://example.com/acme;v=" + random + "/shop/a.yaml", "https://example.com/acme/shop/a.yaml"},
		{"matrix param on the host", "https://example.com;" + short, "https://example.com"},
		{"scp form", "git@example.com:" + random + "/shop", "example.com:" + ph + "/shop"},
		{"scp form token", "example.com:" + ghToken + "/shop.git", "example.com:" + ph + "/shop.git"},
		{"comma list", "https://example.com/acme/a," + ghToken, "https://example.com/acme/a," + ph},
		{"go-getter", "git::https://example.com/acme/" + random + "//base", "git::https://example.com/acme/" + ph + "//base"},
		{"bare token", ghToken, hiddenURL},
		{"bare token in the path", "/" + ghToken + "/", hiddenURL},
		{"no scheme", "example.com/" + ghToken + "/shop", "example.com/" + ph + "/shop"},
		{"kustomize remote", "https://github.com/acme/shop/base/kustomization.yaml", "https://github.com/acme/shop/base/kustomization.yaml"},
		{"no scheme kept", "acme/shop/base/kustomization.yaml", "acme/shop/base/kustomization.yaml"},
		{"version", "https://github.com/acme/shop//base?ref=v1.2.3", "https://github.com/acme/shop//base"},
		{"version in the path", "https://example.com/acme/shop/v1.2.3/release-2026/a.yaml", "https://example.com/acme/shop/v1.2.3/release-2026/a.yaml"},
		{"scp kept", "git@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"port kept", "https://10.0.0.1:6443", "https://10.0.0.1:6443"},
		{"secrets directory kept", "https://github.com/acme/shop/secrets/base", "https://github.com/acme/shop/secrets/base"},
		{"commit kept", "https://github.com/acme/shop/blob/" + strings.Repeat("0a1b2c3d", 5) + "/a.yaml", "https://github.com/acme/shop/blob/" + strings.Repeat("0a1b2c3d", 5) + "/a.yaml"},
		{"token after punctuation", "https://example.com/a/x!" + tok, "https://example.com/a/" + ph},
		{"token after a dollar", "https://example.com/a/$" + tok, "https://example.com/a/" + ph},
		{"token after an ampersand", "https://example.com/a/x&" + tok, "https://example.com/a/" + ph},
		{"token split by tildes", "https://example.com/api/q7Zr2~Lx9Wv~4Kp8N~t3Bm6", "https://example.com/api/" + ph},
		{"token split by a backslash", "https://example.com/api/q7Zr2Lx9Wv\\4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"token after a backslash", "https://example.com/a/x\\" + tok, "https://example.com/a/" + ph},
		{"token split by an escaped semicolon", "https://example.com/api/q7Zr2Lx9Wv%3B4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"token split by an escaped colon", "https://example.com/api/q7Zr2Lx9Wv%3A4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"token split by an escaped dot", "https://example.com/api/q7Zr2Lx9Wv%2E4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"token split by a doubly escaped slash", "https://example.com/api/q7Zr2Lx9Wv%252F4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"token split by a doubly escaped colon", "https://example.com/api/q7Zr2Lx9Wv%253A4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"token split by a dot", "https://example.com/api/q7Zr2Lx9Wv.4Kp8Nt3Bm6", "https://example.com/api/" + ph},
		{"GitHub token split by a dot", "https://example.com/a/ghp_aaaaBBBB.ccccDDDDeeeeFFFFggggHHHHiiii", "https://example.com/a/" + ph},
		{"escaped name", "https://example.com/p%61ssword/abc123", "https://example.com/p%61ssword/" + ph},
		{"fullwidth token", "https://example.com/a/" + fullwidth(tok), "https://example.com/a/" + ph},
		{"git repo kept", "https://github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"double slash kept", "https://github.com/acme/shop//deploy", "https://github.com/acme/shop//deploy"},
		{"OCI chart kept", "oci://ghcr.io/acme/charts/shop:1.2.3", "oci://ghcr.io/acme/charts/shop:1.2.3"},
		{"chart archive kept", "https://charts.example.com/acme/shop-1.2.3.tgz", "https://charts.example.com/acme/shop-1.2.3.tgz"},
		{"release asset kept", "https://github.com/acme/shop/releases/download/v0.6.1/shop_linux_amd64.tar.gz", "https://github.com/acme/shop/releases/download/v0.6.1/shop_linux_amd64.tar.gz"},
		{"Azure DevOps kept", "https://dev.azure.com/acme/shop/_git/shop-deploy", "https://dev.azure.com/acme/shop/_git/shop-deploy"},
		{"GitLab group kept", "https://gitlab.com/acme/platform/team-a/shop.git//overlays/prod", "https://gitlab.com/acme/platform/team-a/shop.git//overlays/prod"},
		{"version tag kept", "https://github.com/acme/shop/tree/v2.14.0-rc.1/base", "https://github.com/acme/shop/tree/v2.14.0-rc.1/base"},
		{"key directory kept", "https://github.com/acme/shop/key/base", "https://github.com/acme/shop/key/base"},
		{"token escaped five times", "https://example.com/a/" + escapedTimes(tok, 5) + "/b", "https://example.com/a/" + ph + "/" + ph},
		{"name escaped five times", "https://example.com/" + escapedTimes("password", 5) + "/abc123", "https://example.com/" + ph + "/" + ph},
		{"token escaped four times", "https://example.com/a/" + escapedTimes(tok, 4) + "/b", "https://example.com/a/" + ph + "/b"},
		{"token split by a comma", "https://example.com/a/q7Zr2Lx9Wv,4Kp8Nt3Bm6", "https://example.com/a/" + ph},
		{"token split by a colon", "https://example.com/a/q7Zr2Lx9Wv:4Kp8Nt3Bm6", "https://example.com/a/" + ph},
		{"token split by a semicolon", "https://example.com/a/q7Zr2Lx9Wv;4Kp8Nt3Bm6", "https://example.com/a/" + ph},
		{"token split by a semicolon tail", "https://example.com/a/q7Zr2Lx9Wv;x4Kp8Nt3Bm6/b", "https://example.com/a/" + ph + "/b"},
		{"GitLab token split by a comma", "https://example.com/a/glpat-R8kQ2mZ7v,T4wN9pL3sX6", "https://example.com/a/" + ph},
		{"token split by a colon, no scheme", "example.com/a/q7Zr2Lx9Wv:4Kp8Nt3Bm6/b", "example.com/a/" + ph + "/b"},
		{"bitnami chart kept", "https://charts.bitnami.com/bitnami/nginx-15.14.0.tgz", "https://charts.bitnami.com/bitnami/nginx-15.14.0.tgz"},
		{"jetstack chart kept", "https://charts.jetstack.io/charts/cert-manager-v1.16.2.tgz", "https://charts.jetstack.io/charts/cert-manager-v1.16.2.tgz"},
		{"GitLab tree kept", "https://gitlab.com/acme/shop/-/tree/main/deploy", "https://gitlab.com/acme/shop/-/tree/main/deploy"},
		{"GitHub commit kept", "https://github.com/acme/shop/commit/" + strings.Repeat("0a1b2c3d", 5), "https://github.com/acme/shop/commit/" + strings.Repeat("0a1b2c3d", 5)},
		{"ECR chart kept", "oci://123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/shop:1.2.3", "oci://123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/shop:1.2.3"},
		{"ECR no scheme kept", "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/shop:1.2.3", "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/shop:1.2.3"},
		{"build metadata kept", "oci://ghcr.io/acme/charts/shop:1.2.3-rc.1+build.20261226", "oci://ghcr.io/acme/charts/shop:1.2.3-rc.1+build.20261226"},
		{"digest kept", "ghcr.io/acme/shop/sha256:" + strings.Repeat("0a1b2c3d", 8), "ghcr.io/acme/shop/sha256:" + strings.Repeat("0a1b2c3d", 8)},
		{"tag digest kept", "oci://ghcr.io/acme/charts/shop:sha256:" + strings.Repeat("0a1b2c3d", 8), "oci://ghcr.io/acme/charts/shop:sha256:" + strings.Repeat("0a1b2c3d", 8)},
		{"UUID kept", "https://example.com/acme/3f2b8c1e-7d4a-4e9b-a1c6-5d8e2f7b9a04/shop", "https://example.com/acme/3f2b8c1e-7d4a-4e9b-a1c6-5d8e2f7b9a04/shop"},
		{"UUID after a colon kept", "https://example.com/acme/shop:3f2b8c1e-7d4a-4e9b-a1c6-5d8e2f7b9a04", "https://example.com/acme/shop:3f2b8c1e-7d4a-4e9b-a1c6-5d8e2f7b9a04"},
		{"api-keys kept", "https://github.com/acme/shop/api-keys/rotation", "https://github.com/acme/shop/api-keys/rotation"},
		{"token-exchange kept", "https://auth.example.com/oauth2/token-exchange", "https://auth.example.com/oauth2/token-exchange"},
		{"host and port kept", "example.com:8443/acme/shop", "example.com:8443/acme/shop"},
		{"escaped space kept", "https://github.com/acme/shop/my%20base/kustomization.yaml", "https://github.com/acme/shop/my%20base/kustomization.yaml"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// invoking ShownURL, its defined in url.go
			got := ShownURL(c.in)
			if got != c.want {
				t.Errorf("ShownURL(%q) = %q, want %q", c.in, got, c.want)
			}
			// invoking ShownURL again and checking its the same, the result is deterministic
			if again := ShownURL(c.in); again != got {
				t.Errorf("ShownURL(%q) gave %q then %q", c.in, got, again)
			}
		})
	}
}

// check ShownSource keeps a digest-pinned image and the git user of an SSH repo, and still drops any other user, password or query
func TestShownSource(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	cases := []struct{ name, in, want string }{
		{"digest-pinned image", "us-docker.pkg.dev/acme/shop/config@" + digest, "us-docker.pkg.dev/acme/shop/config@" + digest},
		{"tag and digest", "us-docker.pkg.dev/acme/shop/config:v1@" + digest, "us-docker.pkg.dev/acme/shop/config:v1@" + digest},
		{"image with userinfo", "ci:tok3n-value@registry.example.com/acme/shop/config", "registry.example.com/acme/shop/config"},
		{"digest image with userinfo", "ci:tok3n-value@registry.example.com/acme/shop/config@" + digest, hiddenURL},
		{"scp git user", "git@github.com:acme/shop.git", "git@github.com:acme/shop.git"},
		{"ssh git user", "ssh://git@github.com/acme/shop.git", "ssh://git@github.com/acme/shop.git"},
		{"scp other user", "deploy@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"scp git user with password", "git:tok3n-value@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"ssh other user", "ssh://deploy@github.com/acme/shop.git", "ssh://github.com/acme/shop.git"},
		{"ssh git user with password", "ssh://git:tok3n-value@github.com/acme/shop.git", "ssh://github.com/acme/shop.git"},
		{"two users before git", "ci:tok3n@git@github.com:acme/shop.git", "github.com:acme/shop.git"},
		{"https git user", "https://git@github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"https user and token", "https://ci:tok3n-value@github.com/acme/shop.git", "https://github.com/acme/shop.git"},
		{"token query", "https://github.com/acme/shop.git?private_token=tok3n-value", "https://github.com/acme/shop.git"},
		{"scp git user and token query", "git@github.com:acme/shop.git?private_token=tok3n-value", "git@github.com:acme/shop.git"},
		{"slash in the password", "https://deploy:pa/ss@github.com/acme/shop", hiddenURL},
		{"fullwidth at", "deploy\uFF20github.com/acme/shop", hiddenURL},
		{"escaped user and password", "user%3Apassw0rd%40github.com/acme/shop", hiddenURL},
		{"chart name", "cart", "cart"},
		{"empty", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// invoking ShownSource, its defined in url.go
			if got := ShownSource(c.in); got != c.want {
				t.Errorf("ShownSource(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

// check a release's chart home page and sources are cleaned, and one that cant be is left out
func TestHelmReleaseURLsCleaned(t *testing.T) {
	js := `{"name":"web","namespace":"shop","version":1,"info":{"status":"deployed"},
	  "chart":{"metadata":{"name":"shop","version":"1.0.0","home":"https://deploy:tok3n-value@charts.example.com/acme?token=abcdef123456",
	  "sources":["https://tok3n-value@github.com/acme/shop","https://deploy:pa/ss@github.com/acme/shop","https://github.com/acme/shop#main"]}}}`
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	_, _ = w.Write([]byte(js))
	_ = w.Close()
	helm := base64.StdEncoding.EncodeToString(gz.Bytes())
	o := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "helm.sh/release.v1",
		"metadata": map[string]any{"name": "sh.helm.release.v1.web.v1", "namespace": "shop"},
		"data":     map[string]any{"release": base64.StdEncoding.EncodeToString([]byte(helm))},
	}})
	// invoking Process to read the release record, its defined in redact.go
	if _, _, err := (SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	h := o.HelmRelease
	// checking if the home page and sources came out cleaned, with the unsafe source left out
	if h == nil || h.Home != "https://charts.example.com/acme" ||
		!slices.Equal(h.Sources, []string{"https://github.com/acme/shop", "https://github.com/acme/shop"}) {
		t.Fatalf("release %v", h)
	}
}

// escapedTimes takes an ASCII value and gives it back with every byte percent-escaped n times over
func escapedTimes(s string, n int) string {
	var b strings.Builder
	// going through each byte, escaping it once, then escaping the % n-1 more times
	for i := 0; i < len(s); i++ {
		b.WriteString("%" + strings.Repeat("25", n-1) + strings.ToUpper(hex.EncodeToString([]byte{s[i]})))
	}
	return b.String()
}

// fullwidth takes an ASCII value and gives it back in fullwidth forms, U+FF01 to U+FF5E, which NFKC folds back to ASCII
func fullwidth(s string) string {
	var b strings.Builder
	// going through each byte, moving the printable ones to their fullwidth form
	for _, r := range s {
		if r > ' ' && r <= '~' {
			r += 0xFF01 - '!'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
