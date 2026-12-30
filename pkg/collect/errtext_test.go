package collect

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// check what a finding keeps of an error, L-3, the type, the namespace and an object's name survive, one ending in key or token too, and an i/o timeout is its class
// and only a name that reads as a credential goes, each value made up
func TestWarnErrorKeepsNames(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "shop.acme.io", Version: "v1", Resource: "apikeys"}
	ioTimeout := &url.Error{Op: "Get", URL: "https://api.shop.example:6443/apis?token=made-up-1", Err: &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}}
	for prefix, c := range map[string]struct {
		err  error
		want string
	}{
		gvr.String(): {ioTimeout, "shop.acme.io/v1, Resource=apikeys: timeout (host api.shop.example:6443)"},
		fmt.Sprintf("namespace %q", "secret-store"): {apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, "secret-store", errors.New("password=made-up-2")),
			`namespace "secret-store": forbidden (HTTP 403 Forbidden; namespaces secret-store)`},
		gvr.String() + " shop-key":                                      {apierrors.NewInternalError(errors.New("made-up-3")), "shop.acme.io/v1, Resource=apikeys shop-key: internal error (HTTP 500 InternalError)"},
		gvr.String() + " ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8": {apierrors.NewInternalError(errors.New("x")), "shop.acme.io/v1, Resource=apikeys " + redact.Placeholder + ": internal error (HTTP 500 InternalError)"},
	} {
		res := &Result{}
		res.warnError("LIST_FAILED", prefix, c.err)
		if got := res.Findings[0].GetMessage(); got != c.want {
			t.Errorf("warnError(%q) = %q, want %q", prefix, got, c.want)
		}
	}
}

// check a discovery that failed for some group versions keeps each one's class, never the text, and a group version that isnt a plain name is left out
func TestDiscoveryPartialText(t *testing.T) {
	err := &discover.PartialError{Failed: map[string]error{
		"metrics.k8s.io/v1beta1": apierrors.NewServiceUnavailable("made-up-1"),
		"acme.io/v1":             &url.Error{Op: "Get", URL: "https://u:made-up-2" + "@" + "x.shop.example/", Err: errors.New("made-up-3")},
		"password=made-up-4":     errors.New("x"),
	}}
	res := &Result{}
	res.warnError("DISCOVERY_PARTIAL", "", fmt.Errorf("wrapped: %w", err))
	want := "3 group versions failed discovery; acme.io/v1: other (host x.shop.example); metrics.k8s.io/v1beta1: unavailable (HTTP 503 ServiceUnavailable)"
	if got := res.Findings[0].GetMessage(); got != want {
		t.Errorf("DISCOVERY_PARTIAL = %q, want %q", got, want)
	}
}

// check the SecretsNotListed wording claims a refusal only for the namespaces the cluster answered for, and names how many when some did
func TestSecretsMessageCounts(t *testing.T) {
	for _, c := range []struct {
		denied, unknown []string
		want            string
	}{
		{[]string{"a"}, nil, "Secrets weren't listed (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"},
		{[]string{"a"}, []string{"a"}, "Secrets weren't listed (the cluster couldn't say which namespaces allow them, so they weren't tried in 1 namespace)"},
		{[]string{"a", "b"}, []string{"a"}, "Secrets weren't listed (the cluster couldn't say which namespaces allow them, so they weren't tried in 1 namespace; its role refuses them in 1 namespace)"},
		{[]string{"a", "b", "c"}, []string{"a"}, "Secrets weren't listed (the cluster couldn't say which namespaces allow them, so they weren't tried in 1 namespace; its role refuses them in 2 namespaces)"},
	} {
		if got := secretsMessage("", c.denied, c.unknown); got != c.want {
			t.Errorf("secretsMessage(%v, %v) = %q, want %q", c.denied, c.unknown, got, c.want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
