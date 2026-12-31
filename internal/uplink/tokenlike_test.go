// tests that an error ingest or a proxy sends with a token of a shape no detector knows never reaches an error or a log, with fake values only

package uplink

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeBearer is a fake bearer token, a shape the gatekeeper's contract.Detect doesnt know
const fakeBearer = "acmeshopfakevalue0123456789"

// check that TokenLike knows an auth scheme with a value and a long mixed run, and keeps plain wording
func TestTokenLike(t *testing.T) {
	for _, s := range []string{"invalid Bearer " + fakeBearer, "authorization: Basic YWNtZTpzaG9wZmFrZXZhbHVl", "key acmeshopfake0123456789", "api-key=acmeshopfakevaluexyz",
		"Bearer acme\u200bshopfakevalue0123456789", "Bearer acme-shop-fake-value", "Bearer acmeshopfakeab", "Basic YWNtZTpzaG9w"} {
		if !TokenLike(s) {
			t.Errorf("TokenLike missed a token in a %d-byte text", len(s))
		}
	}
	for _, s := range []string{"cluster not enrolled", "basic validation failed", "snapshot 0193b6f0-0000-7000-8000-000000000009 refused",
		`Post "https://ingest.acme.test/v1/health": dial tcp: connection refused`, "ingest reads snapshot schema v1alpha1"} {
		if TokenLike(s) {
			t.Errorf("TokenLike left out plain wording: %q", s)
		}
	}
}

// check that an ingest answer whose error field holds a bearer token is left out of the error, with a credential check that doesnt know the shape, as the gatekeeper's
func TestUnknownTokenShapeLeftOut(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":"invalid Bearer `+fakeBearer+`"}`)
	}))
	t.Cleanup(srv.Close)
	in := &Ingest{URL: srv.URL, cert: &tls.Certificate{}, mutual: srv.Client(), plain: srv.Client(), Now: time.Now,
		HasCredential: func(string) bool { return false }}
	_, err := in.Send(context.Background(), Entry{ID: "0193b6f0-0000-7000-8000-000000000009"})
	if err == nil || strings.Contains(err.Error(), fakeBearer) {
		t.Fatalf("want an error without the token, got one holding it: %v", err != nil)
	}
	if got := in.errorText(errors.New("refused: Bearer " + fakeBearer)); strings.Contains(got, fakeBearer) {
		t.Fatal("errorText kept the token")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
