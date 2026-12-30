// tests what the cli says when the kubeconfig or the cluster cant be used, and the insecure context warning

package main

import (
	"context"
	"crypto/x509"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

// check that a missing, empty or malformed kubeconfig, no current context and an unknown context each fail with a clear message, never client-go's hint
func TestKubeconfigErrors(t *testing.T) {
	dir := t.TempDir()
	// write takes a file name and its content, writes it to the temp directory and gives back its path
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// a kubeconfig with two contexts and no current one
	two := `apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: a, context: {cluster: c, user: u}}, {name: b, context: {cluster: c, user: u}}]
`
	for _, c := range []struct {
		name, kubeconfig, context, want string
	}{
		{"missing --kubeconfig", filepath.Join(dir, "nope"), "", "no such file"},
		{"empty", write("empty", ""), "", "no kubeconfig found"},
		{"malformed", write("bad", "clusters: [ {"), "", "yaml doesn't parse at line 1"},
		{"no current context", write("two", two), "", "pass --context with one of a, b"},
		{"unknown context", filepath.Join(dir, "two"), "prod", `no context "prod"; its contexts are: a, b`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("KUBECONFIG", "")
			// invoking loadConfig on each case, its defined in kubeconfig.go
			_, err := loadConfig(c.kubeconfig, c.context)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want %q", err, c.want)
			}
			// checking if client-go's own hint about KUBERNETES_MASTER made it into the message
			if err != nil && strings.Contains(err.Error(), "KUBERNETES_MASTER") {
				t.Errorf("client-go's hint leaked: %v", err)
			}
		})
	}
}

// check that each kind of failed first request, 401, 403, refused, missing credential plugin and bad certificate, is explained in the user's terms
func TestUnreachableErrors(t *testing.T) {
	gr := schema.GroupResource{}
	for _, c := range []struct {
		err  error
		want string
	}{
		{apierrors.NewUnauthorized("no"), "rejected the credentials of context prod (401"},
		{apierrors.NewForbidden(gr, "", errors.New("no")), "403 Forbidden"},
		{&url.Error{Op: "Get", URL: "https://x/version", Err: &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}}, "connection refused. Is the cluster running?"},
		{&url.Error{Op: "Get", URL: "https://x/version", Err: errors.New("getting credentials: exec: executable aws not found")}, "running `aws`, which is not installed"},
		{x509.UnknownAuthorityError{}, "certificate authority may be out of date"},
	} {
		// invoking explainUnreachable on each error, its defined in kubeconfig.go
		if got := explainUnreachable(c.err, "prod", "https://x").Error(); !strings.Contains(got, c.want) {
			t.Errorf("%v: got %q, want %q", c.err, got, c.want)
		}
	}
}

// check that a user and password in the kubeconfig's server URL never show in the message
func TestUnreachableHidesServerCredentials(t *testing.T) {
	// invoking explainUnreachable, its defined in kubeconfig.go
	got := explainUnreachable(&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "prod", "https://admin:tok3n-value@k8s.example.com:6443").Error()
	if !strings.Contains(got, "at https://k8s.example.com:6443:") || strings.Contains(got, "tok3n-value") {
		t.Errorf("got %q, want the server without its credentials", got)
	}
}

// check that a kubeconfig thats a directory or cant be read says so clearly, and a ~ the shell left alone is the home directory
func TestKubeconfigFileErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if _, err := loadConfig(dir, ""); err == nil || !strings.Contains(err.Error(), "is a directory, not a kubeconfig file") {
		t.Errorf("directory: %v", err)
	}
	// checking if a file mode can make the kubeconfig unreadable, if so an unreadable one is tried
	// windows ignores the mode, and root reads any file
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		p := filepath.Join(dir, "config")
		if err := os.WriteFile(p, []byte("apiVersion: v1\nkind: Config\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		if _, err := loadConfig(p, ""); err == nil || !strings.Contains(err.Error(), "can't read it (permission denied)") {
			t.Errorf("unreadable: %v", err)
		}
	}
	// checking that ~ is read as HOME, so the error names the full path
	if _, err := loadConfig("~/missing", ""); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, "missing")+": no such file") {
		t.Errorf("~: %v", err)
	}
}

// check that a context with insecure-skip-tls-verify gets a warning, and a verified one doesnt
func TestWarnInsecure(t *testing.T) {
	var b strings.Builder
	// invoking warnInsecure on a verified context, then an insecure one, its defined in kubeconfig.go
	warnInsecure(&b, &kubeContext{name: "dev", config: &rest.Config{Host: "https://k.example.com"}})
	if b.Len() != 0 {
		t.Errorf("warned for a verified context: %s", b.String())
	}
	warnInsecure(&b, &kubeContext{name: "dev", config: &rest.Config{Host: "https://k.example.com", TLSClientConfig: rest.TLSClientConfig{Insecure: true}}})
	if !strings.Contains(b.String(), "context dev skips the API server's certificate check") {
		t.Errorf("no warning: %q", b.String())
	}
}

// check that a malformed kubeconfig, or a bad proxy-url, fails without quoting the file, as client-go's own message can hold a token or password
func TestKubeconfigErrorsHideValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	dir := t.TempDir()
	for _, c := range []struct{ name, content, want string }{
		{"complex key", "apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    ? {token: " + v + "}\n    : x\n", "doesn't parse"},
		{"bad type", "apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user: [" + v + "]\n", "doesn't parse"},
		{"proxy-url", "apiVersion: v1\nkind: Config\ncurrent-context: a\nclusters: [{name: c, cluster: {server: \"https://127.0.0.1:1\", proxy-url: \"http://u:" + v + "@proxy:bad port\"}}]\n" +
			"users: [{name: u, user: {token: t}}]\ncontexts: [{name: a, context: {cluster: c, user: u}}]\n", "proxy-url"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(dir, strings.ReplaceAll(c.name, " ", "-"))
			if err := os.WriteFile(p, []byte(c.content), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("KUBECONFIG", "")
			// invoking loadConfig, its defined in kubeconfig.go
			_, err := loadConfig(p, "")
			if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), p) && c.name != "proxy-url" {
				t.Errorf("got %v, want %q and the path, without the content", err, c.want)
			}
		})
	}
}

// check that a token in the server URL, in its user, path or query, never shows when the URL is malformed or the request to it fails
func TestUnreachableHidesURLValues(t *testing.T) {
	// split so the scanners dont read it as a real token
	v := "ghp_" + "Zx9Qk2Lm" + "Wv7Rt4Np" + "Ys3Hd8Fb" + "Jc6Ue1Ga"
	// checking a server URL client-go cant parse, for each place a token can be
	for _, server := range []string{"https://admin:" + v + "@api.acme internal:6443", "https://127.0.0.1:1/%zz?token=" + v} {
		// invoking checkReachable, its defined in kubeconfig.go
		err := checkReachable(context.Background(), &kubeContext{name: "prod", config: &rest.Config{Host: server}})
		if err == nil || strings.Contains(err.Error(), v[4:12]) || !strings.Contains(err.Error(), "server URL") {
			t.Errorf("%s: got %v, want a fixed reason without the URL", server[:14], err)
		}
	}
	// checking a request whose url.Error quotes a path holding the token, for a certificate failure and any other
	for _, inner := range []error{errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"), errors.New("EOF")} {
		e := &url.Error{Op: "Get", URL: "https://u:***@127.0.0.1:1/p" + v + "/version?timeout=15s", Err: inner}
		// invoking explainUnreachable, its defined in kubeconfig.go
		if got := explainUnreachable(e, "prod", "https://127.0.0.1:1/p"+v).Error(); strings.Contains(got, v[4:12]) {
			t.Errorf("got %q, want the request URL left out", got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
