// tests that a URL copied into the snapshot loses any credential, and a release's chart home page and sources with it

package redact

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
