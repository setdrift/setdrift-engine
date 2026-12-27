// tests the ingest client's own parts, the agent's and the gatekeeper's tests run it against a fake ingest end to end

package uplink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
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

// check a 200 to a health report with an empty or blank body asks for nothing, and one that isn't JSON is an error that doesn't quote the body
func TestReportHealthAnswers(t *testing.T) {
	cases := []struct {
		name, body string
		fail, now  bool
	}{
		{"empty", "", false, false},
		{"blank", " \n\t", false, false},
		{"a request", `{"snapshot_now":true}`, false, true},
		{"a proxy's page", "<html>login acme-token</html>", true, false},
		{"cut short", `{"snapshot_now":`, true, false},
	}
	for _, tc := range cases {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, tc.body)
		}))
		in := &Ingest{URL: srv.URL, cert: &tls.Certificate{}, mutual: srv.Client()}
		reply, err := in.ReportHealth(context.Background(), agentprotocol.Health{})
		srv.Close()
		if (err != nil) != tc.fail || reply.SnapshotNow != tc.now {
			t.Errorf("%s: got %+v, %v", tc.name, reply, err)
		}
		if err != nil && (strings.Contains(err.Error(), "acme-token") || strings.Contains(err.Error(), "<")) {
			t.Errorf("%s: the error quotes the body: %v", tc.name, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
