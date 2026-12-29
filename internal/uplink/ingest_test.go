// tests the ingest client's own parts, the agent's and the gatekeeper's tests run it against a fake ingest end to end

package uplink

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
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
		{"a number for a bool", `{"snapshot_now":123456}`, true, false},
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
		if err != nil && (strings.Contains(err.Error(), "acme-token") || strings.Contains(err.Error(), "<") || strings.Contains(err.Error(), "123456")) {
			t.Errorf("%s: the error quotes the body: %v", tc.name, err)
		}
		// checking if a body that isnt JSON gets the error that says so
		if err != nil && !strings.Contains(err.Error(), "check --ingest-url") {
			t.Errorf("%s: want the error that the body isn't JSON, got %v", tc.name, err)
		}
	}
}

// cutAt gives back a handler that answers 200 with a Content-Length of 100 and only body, then closes the connection cleanly, as a server or proxy dropping it does
func cutAt(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = rw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n" + body)
		_ = rw.Flush()
		_ = c.Close()
	}
}

// check that a health answer cut off mid-body, by a dropped or reset connection or the request's deadline, comes back as that error, not as a body that isn't JSON, and quotes none of the body
func TestReportHealthCutOff(t *testing.T) {
	const part = `{"snapshot_now":"acme-token`
	cases := []struct {
		name string
		ctx  time.Duration
		h    http.HandlerFunc
		is   func(error) bool
	}{
		{"a reset connection", time.Minute, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			// closing the TCP connection under TLS with a linger of zero, a reset rather than TLS's own clean close
			if tc, ok := c.(*tls.Conn); ok {
				c = tc.NetConn()
			}
			if tcp, ok := c.(*net.TCPConn); ok {
				_ = tcp.SetLinger(0)
			}
			_ = c.Close()
		}, func(err error) bool {
			var ne net.Error
			return errors.As(err, &ne)
		}},
		{"a connection dropped mid-body", time.Minute, cutAt(part), func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }},
		{"a connection dropped before the body", time.Minute, cutAt(""), func(err error) bool { return errors.Is(err, io.ErrUnexpectedEOF) }},
		{"the request's deadline", 300 * time.Millisecond, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, part)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, func(err error) bool { return errors.Is(err, context.DeadlineExceeded) }},
	}
	for _, tc := range cases {
		srv := httptest.NewTLSServer(tc.h)
		in := &Ingest{URL: srv.URL, cert: &tls.Certificate{}, mutual: srv.Client()}
		ctx, cancel := context.WithTimeout(context.Background(), tc.ctx)
		_, err := in.ReportHealth(ctx, agentprotocol.Health{})
		cancel()
		srv.Close()
		// checking if its the error that cut it off, passed on, and none of the body
		if err == nil || !tc.is(err) || strings.Contains(err.Error(), "check --ingest-url") {
			t.Errorf("%s: want the error that cut it off, got %v", tc.name, err)
		}
		if err != nil && (strings.Contains(err.Error(), "acme-token") || strings.Contains(err.Error(), "snapshot_now")) {
			t.Errorf("%s: the error quotes the body: %v", tc.name, err)
		}
	}
}

// cleanEndBody gives part of a JSON body, then waits for the deadline and ends cleanly, as a transport that read the terminating chunk before it saw the cancel does
type cleanEndBody struct {
	ctx  context.Context
	part *strings.Reader
}

func (b *cleanEndBody) Read(p []byte) (int, error) {
	if b.part.Len() > 0 {
		return b.part.Read(p)
	}
	<-b.ctx.Done()
	return 0, io.EOF
}
func (b *cleanEndBody) Close() error { return nil }

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestReportHealthDeadlineCleanEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c := &http.Client{Transport: rtFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Request: r,
			Body: &cleanEndBody{ctx: ctx, part: strings.NewReader(`{"snapshot_now":"acme-token`)}}, nil
	})}
	in := &Ingest{URL: "https://ingest.acme.test", cert: &tls.Certificate{}, mutual: c}
	_, err := in.ReportHealth(ctx, agentprotocol.Health{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
