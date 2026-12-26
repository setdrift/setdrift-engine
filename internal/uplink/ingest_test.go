// tests the ingest client's own parts, the agent's and the gatekeeper's tests run it against a fake ingest end to end

package uplink

import (
	"context"
	"crypto/x509"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
)

// check that ingest's clients are made once and reused, not one transport per request
func TestIngestReusesClients(t *testing.T) {
	in := &Ingest{}
	mutual, plain := in.client(true), in.client(false)
	if in.client(true) != mutual || in.client(false) != plain || mutual == plain {
		t.Fatal("clients are not kept")
	}
}

// check that an answer's raw text never reaches a log, only a JSON error field without control characters or a credential, and nothing at all without a credential check
func TestIngestMessage(t *testing.T) {
	aws := "AK" + "IA" + strings.Repeat("Q", 16)
	left := "(an error message that looked like it held a credential, left out)"
	in := &Ingest{HasCredential: func(s string) bool { return strings.Contains(s, aws) }}
	for body, want := range map[string]string{
		`raw text quoting {"token":"x"}`:             "(no error message)",
		`{"error":"bad\u0007 field"}`:                "bad field",
		`{"error":"key ` + aws + ` is not allowed"}`: left,
	} {
		if got := in.message(strings.NewReader(body)); got != want {
			t.Errorf("message(%q) = %q, want %q", body, got, want)
		}
	}
	if got := (&Ingest{}).message(strings.NewReader(`{"error":"bad field"}`)); got != left {
		t.Errorf("without a credential check the answer was kept: %q", got)
	}
}

// check that a 403 to a send asks for a renewal at the next Prepare
func TestIngestForbiddenRenews(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	store := &MemoryStore{}
	in := &Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: store, Version: "v0.5.0-test", Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	st, err := store.Load(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.Key, err = NewKey(); err != nil {
		t.Fatal(err)
	}
	if err := in.Prepare(ctx, st); err != nil || !in.Ready() {
		t.Fatalf("not enrolled: %v", err)
	}
	fake.Mu.Lock()
	fake.Status = http.StatusForbidden
	fake.Mu.Unlock()
	if got, _ := in.Send(ctx, Entry{ID: "0193b6f0-0000-7000-8000-000000000009"}); got != Retry {
		t.Fatalf("a 403 gave outcome %v, want a retry", got)
	}
	if !in.renewNow {
		t.Fatal("a 403 did not ask for a renewal")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
