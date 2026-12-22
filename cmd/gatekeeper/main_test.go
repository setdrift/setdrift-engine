// tests the readiness probe's status command and the flags run refuses

package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// check that status gives 0 for a forwarding gatekeeper and 1 for a locked or absent one
func TestStatus(t *testing.T) {
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	listen := srv.URL[strings.LastIndex(srv.URL, ":"):]
	if got := status(listen); got != 0 {
		t.Fatalf("forwarding: %d", got)
	}
	code = http.StatusServiceUnavailable
	if got := status(listen); got != 1 {
		t.Fatalf("locked down: %d", got)
	}
	srv.Close()
	if got := status(listen); got != 1 {
		t.Fatalf("not answering: %d", got)
	}
}

// check that run refuses an ingest URL thats not a plain https base URL
func TestRunRefusesIngestURL(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, u := range []string{"", "http://ingest.example.com", "https://acme:pw@ingest.example.com", "https://ingest.example.com/?a=b"} {
		if err := run(context.Background(), options{ingestURL: u}, log); err == nil || !strings.Contains(err.Error(), "--ingest-url") {
			t.Errorf("%q: %v", u, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
