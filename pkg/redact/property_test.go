// checks the property Scrub keeps for every error SetDrift prints or logs: no secret from outside reaches the text, in any form it can take, at any depth of wrapping, from any source
// SetDrift's own words around it survive, every Kubernetes name in every form it takes survives, and Scrub never panics, each value made up

package redact

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/aws/smithy-go"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
)

// secretForm is one way a secret can be written in an error's text, the text and the part of it that must never show
type secretForm struct{ text, secret string }

// propHex is a made-up 40 character hex token
const propHex = "3f9a0c1d2e3f4a5b6c7d8e9f0a1b2c3d4e5f6a7b"

// secretForms are the forms of a secret an error can carry: keyed, quoted, JSON, escaped, URL-encoded, fullwidth, a flag, an auth scheme, a URL's query or userinfo with and without a scheme, spaced, bare and shaped, and base64
var secretForms = map[string]secretForm{
	"key=value":         {"password=made-up-f1", "made-up-f1"},
	"json":              {`{"password":"made-up-f2"}`, "made-up-f2"},
	"url-encoded":       {"password%3Dmade-up-f3", "made-up-f3"},
	"escaped json":      {`{\"token\":\"made-up-f4\"}`, "made-up-f4"},
	"key: value":        {"token: made-up-f5", "made-up-f5"},
	"bearer":            {"Authorization: Bearer made-up-f6", "made-up-f6"},
	"path query":        {"/blob?sv=2020&sig=made-up-f7", "made-up-f7"},
	"bare userinfo":     {"user:made-up-f8" + "@" + "host.example/x", "made-up-f8"},
	"url userinfo":      {"https://user:made-up-f9" + "@" + "host.example/x", "made-up-f9"},
	"spaced password":   {"password made-up-f10 for user", "made-up-f10"},
	"bare hex":          {"cfg " + propHex, propHex},
	"base64":            {"blob " + base64.StdEncoding.EncodeToString([]byte(`{"password":"made-up-f12"}`)), "made-up-f12"},
	"shaped as a key":   {`{"ghp_` + strings.Repeat("a1B2", 9) + `":"x"}`, strings.Repeat("a1B2", 9)},
	"fullwidth":         {"password：made-up-f14", "made-up-f14"},
	"mysql flag":        {"mysql -pmade-up-f15", "made-up-f15"},
	"signed key":        {"sv=2020&sig=made-up-f16", "made-up-f16"},
	"double encoded":    {"password%253Dmade-up-f17", "made-up-f17"},
	"query in url":      {"https://h.acme.test/x?token=made-up-f18", "made-up-f18"},
	"glued after query": {"get /v1/x?token=made-up-f19", "made-up-f19"},
}

// wrapping is one way SetDrift's code puts an error's text in its own, the words of its own it must keep
type wrapping struct {
	wrap  func(text string) error
	words string
}

// leaf is an error from outside, of a type Scrub doesnt know, with the text as it was sent
type leaf struct{ text string }

func (e *leaf) Error() string { return e.text }

// ownWrap is an error of SetDrift's own that says its text is its words and what it wraps
type ownWrap struct {
	words string
	err   error
}

func (e *ownWrap) Error() string { return e.words + ": " + e.err.Error() }
func (e *ownWrap) Unwrap() error { return e.err }
func (e *ownWrap) OwnText()      {}

// wrappings are each depth and way of wrapping: SetDrift's own words with the text in them, wrapped once, three times, joined, in an aggregate, in its own type, and in a request's error
var wrappings = map[string]wrapping{
	"words":    {func(s string) error { return errors.New("reading cfg " + s) }, "reading cfg"},
	"words %s": {func(s string) error { return fmt.Errorf("applying shop %s: %w", s, errors.New("boom")) }, "applying shop"},
	"wrapped":  {func(s string) error { return fmt.Errorf("listing: %w", errors.New(s)) }, "listing"},
	"three deep": {func(s string) error {
		return fmt.Errorf("a: %w", fmt.Errorf("b: %w", fmt.Errorf("c %s: %w", s, errors.New("boom"))))
	}, "a: b: c"},
	"joined":    {func(s string) error { return errors.Join(errors.New("first"), fmt.Errorf("second %s", s)) }, "first"},
	"aggregate": {func(s string) error { return utilerrors.NewAggregate([]error{errors.New("one"), errors.New(s)}) }, "one"},
	"own type":  {func(s string) error { return &ownWrap{words: "checking", err: errors.New(s)} }, "checking"},
	"request": {func(s string) error {
		return fmt.Errorf("posting: %w", &url.Error{Op: "Post", URL: "https://h.acme.test/x", Err: errors.New(s)})
	}, "posting: Post h.acme.test"},
	"outside leaf":   {func(s string) error { return fmt.Errorf("calling: %w", &leaf{s}) }, "calling: error (redact.leaf)"},
	"value split":    {func(s string) error { return fmt.Errorf("x %s%w", s[:len(s)/2], errors.New(s[len(s)/2:])) }, "x"},
	"%v of an error": {func(s string) error { return fmt.Errorf("deleting: %v", errors.New(s)) }, "deleting"},
}

// sources are the errors from outside, each with the secret in its text, and the class Scrub must give, never the text
func sources(s string) map[string]struct {
	err  error
	want string
} {
	az := &azcore.ResponseError{ErrorCode: "Made: " + s, StatusCode: 403, RawResponse: &http.Response{StatusCode: 403, Request: &http.Request{Method: "GET", URL: &url.URL{Scheme: "https", Host: "management.azure.com", Path: "/x", RawQuery: s}}}}
	return map[string]struct {
		err  error
		want string
	}{
		"client-go":     {apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "db", errors.New(s)), "forbidden (HTTP 403 Forbidden; secrets db)"},
		"client-go 500": {&apierrors.StatusError{ErrStatus: metav1.Status{Code: 500, Reason: metav1.StatusReasonInternalError, Message: s}}, "internal error (HTTP 500 InternalError)"},
		"aws":           {&smithy.OperationError{ServiceID: "EKS", OperationName: "DescribeCluster", Err: &smithy.GenericAPIError{Code: "AccessDenied", Message: s}}, "AWS EKS DescribeCluster"},
		"azure":         {az, "error (exported.ResponseError)"},
		"gcp rest body": {&leaf{`{"error":{"code":403,"message":"` + s + `"}}`}, "error (redact.leaf)"},
	}
}

// check Scrub keeps no secret, in every form, through every wrapping and from every source, and keeps SetDrift's own words
func TestScrubProperty(t *testing.T) {
	for fn, f := range secretForms {
		for wn, w := range wrappings {
			got := Scrub(w.wrap(f.text))
			if strings.Contains(got, f.secret) || !strings.Contains(got, w.words) || strings.ContainsRune(got, 0) {
				t.Errorf("%s in %s: Scrub = %q, want %q kept and no %q", fn, wn, got, w.words, f.secret)
			}
		}
		for sn, src := range sources(f.text) {
			for _, err := range []error{src.err, fmt.Errorf("reading shop: %w", src.err), fmt.Errorf("a: %w", fmt.Errorf("b: %w", src.err))} {
				got := Scrub(err)
				if strings.Contains(got, f.secret) || !strings.Contains(got, src.want) {
					t.Errorf("%s from %s: Scrub = %q, want %q in it and no %q", fn, sn, got, src.want, f.secret)
				}
			}
		}
	}
}

// check a secret split across an error and what it wraps never shows, the key in the words around and the value in the error wrapped, or the other way round
func TestScrubSplitSecret(t *testing.T) {
	for name, err := range map[string]error{
		"key=%w":          fmt.Errorf("password=%w", errors.New("made-up-s1")),
		"key: %w":         fmt.Errorf("password: %w", errors.New("made-up-s1")),
		"bearer %w":       fmt.Errorf("Authorization: Bearer %w", errors.New("made-up-s1")),
		"userinfo %w":     fmt.Errorf("get https://user:%w@host.example/x", errors.New("made-up-s1")),
		"query %w":        fmt.Errorf("get /x?sig=%w", errors.New("made-up-s1")),
		"key in wrapped":  fmt.Errorf("%wmade-up-s1", errors.New("token=")),
		"json split":      fmt.Errorf(`{"password":"%w"}`, errors.New("made-up-s1")),
		"deep split":      fmt.Errorf("a: %w", fmt.Errorf("token=%w", fmt.Errorf("%w", errors.New("made-up-s1")))),
		"password spaced": fmt.Errorf("password %w", errors.New("made-up-s1")),
	} {
		if got := Scrub(err); strings.Contains(got, "made-up-s1") {
			t.Errorf("%s: Scrub = %q", name, got)
		}
	}
}

// check every Kubernetes name, in every form it takes, survives: a resource with its subresource, group-qualified, a namespace, a role's or a binding's name, a webhook's, a policy's, in an RBAC refusal, in the details and in SetDrift's own words
// a word like token, secret, password or credentials in a name doesnt drop it, as a cluster shows each to anyone who can read RBAC
func TestNamesProperty(t *testing.T) {
	names := []string{"serviceaccounts/token", "system:controller:token-cleaner", "vault-token-reviewer", "my-app-tls-secret", "credentials-provider", "token-exchange", "secret-reader", "hunter-password-fake", "external-secrets"}
	for _, n := range names {
		for form, c := range map[string]struct {
			err  error
			want string
		}{
			"rbac resource": {status(403, metav1.StatusReasonForbidden, `x "y" is forbidden: User "u" cannot create resource "`+strings.ToLower(strings.ReplaceAll(n, ":", "-"))+`" in API group "" in the namespace "shop"`, nil), "cannot create " + strings.ToLower(strings.ReplaceAll(n, ":", "-"))},
			"rbac group":    {status(403, metav1.StatusReasonForbidden, `x "y" is forbidden: User "u" cannot get resource "widgets" in API group "`+strings.ReplaceAll(strings.ReplaceAll(n, ":", "-"), "/", ".")+`.acme.io" at the cluster scope`, nil), "widgets." + strings.ReplaceAll(strings.ReplaceAll(n, ":", "-"), "/", ".") + ".acme.io"},
			"rbac ns":       {status(403, metav1.StatusReasonForbidden, `x "y" is forbidden: User "u" cannot get resource "pods" in API group "" in the namespace "`+strings.ReplaceAll(strings.ReplaceAll(n, ":", "-"), "/", "-")+`"`, nil), "in namespace " + strings.ReplaceAll(strings.ReplaceAll(n, ":", "-"), "/", "-")},
			"webhook":       {status(500, metav1.StatusReasonInternalError, `Internal error occurred: failed calling webhook "`+strings.ReplaceAll(strings.ReplaceAll(n, ":", "-"), "/", ".")+`.acme.io": x`, nil), "webhook " + strings.ReplaceAll(strings.ReplaceAll(n, ":", "-"), "/", ".") + ".acme.io"},
			"policy":        {status(422, metav1.StatusReasonInvalid, `deployments.apps "web" is forbidden: ValidatingAdmissionPolicy '`+strings.ReplaceAll(n, "/", "-")+`' with binding '`+strings.ReplaceAll(n, "/", "-")+`-shop' denied request: x`, nil), "policy " + strings.ReplaceAll(n, "/", "-") + " binding " + strings.ReplaceAll(n, "/", "-") + "-shop"},
			"details name":  {apierrors.NewNotFound(schema.GroupResource{Resource: "secrets"}, strings.ReplaceAll(n, "/", "-")), "secrets " + strings.ReplaceAll(n, "/", "-")},
			"own words":     {fmt.Errorf("deleting rolebinding %s: %w", n, errors.New("boom")), "deleting rolebinding " + n},
		} {
			if got := Scrub(fmt.Errorf("applying: %w", c.err)); !strings.Contains(got, c.want) {
				t.Errorf("%s as %s: Scrub = %q, want %q in it", n, form, got, c.want)
			}
		}
		if got := RBACName(n); got != n {
			t.Errorf("RBACName(%q) = %q", n, got)
		}
	}
	// checking a name shaped like a credential is still left out, in each place a name goes
	for _, n := range []string{propHex, "ghp_" + strings.Repeat("a1B2", 9), "xK9mQ2pL7vR4tN8wZ3bY6c"} {
		if got := RBACName(n); got != NameLeftOut {
			t.Errorf("RBACName(%q) = %q", n, got)
		}
		if got := refusedBy(`admission webhook "` + n + `" denied the request`); got != "" {
			t.Errorf("refusedBy kept %q: %q", n, got)
		}
	}
}

// check the first sentence that matches decides, even when its name isnt kept, so a later sentence never reads the free text after it
func TestFirstRefusalDecides(t *testing.T) {
	rs := []refusal{
		{webhookDenied, sayWebhook},
		// a sentence matched anywhere, which would read a webhook's free-text reason if the first didnt decide
		{rbacAnywhere, func(g []string) string { return "read " + g[1] }},
	}
	m := `admission webhook "` + propHex + `" denied the request: x cannot made-up-r1 resource`
	if got := firstRefusal(m, rs); got != "" {
		t.Errorf("firstRefusal = %q, want the first sentence to decide", got)
	}
	if got := firstRefusal("x cannot list resource", rs); got != "read list" {
		t.Errorf("firstRefusal = %q, want the second sentence when the first doesnt match", got)
	}
}

// rbacAnywhere is an unanchored sentence for TestFirstRefusalDecides
var rbacAnywhere = regexp.MustCompile(`cannot ([a-z0-9-]+) resource`)

// check the forms round 6 found, each exactly, the redaction never glued to what follows, and the words that look like them but hold nothing kept
func TestScrubReviewForms(t *testing.T) {
	inner := errors.New("boom")
	digest := "sha256:" + strings.Repeat("ab12", 16)
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"glued query":      {fmt.Errorf("get /v1/x?token=made-up-r1: %w", inner), "get /v1/x?(a query, left out) boom"},
		"glued key":        {fmt.Errorf("token=made-up-r2: %w", inner), "token=SETDRIFT_REDACTED boom"},
		"hex":              {fmt.Errorf("cfg %s: %w", propHex, inner), "cfg SETDRIFT_REDACTED: boom"},
		"sig path":         {fmt.Errorf("get /blob?sv=2020&sig=made-up-r3: %w", inner), "get /blob?(a query, left out): boom"},
		"bare userinfo":    {fmt.Errorf("get user:made-up-r4@host.example/x: %w", inner), "get SETDRIFT_REDACTED@host.example/x: boom"},
		"spaced password":  {fmt.Errorf("password made-up-r5 for user: %w", inner), "password SETDRIFT_REDACTED for user: boom"},
		"nil %w":           {fmt.Errorf("plain %w", nil), "plain %!w(<nil>)"},
		"digest kept":      {fmt.Errorf("pulling acme/shop@%s: %w", digest, inner), "pulling acme/shop@" + digest + ": boom"},
		"image kept":       {fmt.Errorf("pulling acme/shop:1.0@%s: %w", digest, inner), "pulling acme/shop:1.0@" + digest + ": boom"},
		"short image kept": {fmt.Errorf("pulling shop:1.0@%s: %w", digest, inner), "pulling shop:1.0@" + digest + ": boom"},
		"uuid kept":        {fmt.Errorf("binding pvc-0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b: %w", inner), "binding pvc-0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b: boom"},
		"password words":   {fmt.Errorf("password is wrong for user shop: %w", inner), "password is wrong for user shop: boom"},
		"question kept":    {fmt.Errorf("is it ready? %w", inner), "is it ready? boom"},
		"names kept":       {fmt.Errorf("deleting secret my-app-tls-secret in shop: %w", inner), "deleting secret my-app-tls-secret in shop: boom"},
	} {
		if got := Scrub(c.err); got != c.want {
			t.Errorf("%s: Scrub = %q, want %q", name, got, c.want)
		}
	}
}

// check Scrub never panics and never shows a secret after a key, whatever the words around it and the error it wraps
func FuzzScrub(f *testing.F) {
	for _, s := range []string{"x \x0099\x00 ", "a \x000\x00", "%!w(<nil>)", "password=", "https://user:", "get /x?sig=", "\x00", "0", "1"} {
		f.Add(s, "inner", "madeUpQ7x")
	}
	f.Fuzz(func(t *testing.T, outer, inner, secret string) {
		inn := errors.New(inner)
		for _, err := range []error{
			fmt.Errorf(strings.ReplaceAll(outer, "%", "%%")+" %w", inn),
			fmt.Errorf("%w "+strings.ReplaceAll(outer, "%", "%%")+" %w", inn, errors.New(outer)),
			errors.Join(errors.New(outer), fmt.Errorf("%s: %w", outer, inn)),
			utilerrors.NewAggregate([]error{inn, errors.New(outer)}),
			fmt.Errorf("x %w", nil),
		} {
			_ = Scrub(err)
		}
		// checking a secret after a key never shows, in the words, split across the wrapping, or wrapped
		if len(secret) < 8 || strings.ContainsAny(secret, " \t\r\n\"'%\\:=@/?&;,()[]{}<>+") || strings.IndexFunc(secret, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) >= 0 || strings.Contains(outer, secret) || strings.Contains("password token reading x setdriftline", secret) {
			return
		}
		for _, err := range []error{
			fmt.Errorf("reading %s: %w", "password="+secret, inn),
			fmt.Errorf("password=%w", errors.New(secret)),
			fmt.Errorf("reading: %w", errors.New("token: "+secret)),
		} {
			if got := Scrub(err); strings.Contains(strings.ReplaceAll(got, Placeholder, " "), secret) && !strings.Contains(inner, secret) {
				t.Fatalf("Scrub kept %q: %q", secret, got)
			}
		}
	})
}

// check Message never panics and never keeps a value after a key, whatever comes before it
func FuzzMessage(f *testing.F) {
	for _, s := range []string{"", "x", "\x00", "password", "a\nb"} {
		f.Add(s, "madeUpQ7x")
	}
	f.Fuzz(func(t *testing.T, before, secret string) {
		_ = Message(before)
		_ = keptWords(before)
		if len(secret) < 8 || strings.ContainsAny(secret, " \t\r\n\"'%\\:=@/?&;,()[]{}<>+") || strings.IndexFunc(secret, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsPrint(r) }) >= 0 || strings.Contains(before, secret) || strings.ContainsAny(before, "\n\r") {
			return
		}
		for _, s := range []string{before + " password=" + secret, before + " token: " + secret} {
			if got := keptWords(s); strings.Contains(strings.ReplaceAll(got, Placeholder, " "), secret) {
				t.Fatalf("keptWords kept %q: %q", secret, got)
			}
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
