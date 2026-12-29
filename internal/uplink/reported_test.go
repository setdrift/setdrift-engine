// a reported values request whose error quotes a credential ingest sent never logs it

package uplink

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// malformedHeader gives back the URL of a server whose answer has line as a header line, which isnt one, so the client's error quotes it
func malformedHeader(t *testing.T, line string) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\n" + line + "\r\nContent-Length: 0\r\n\r\n"))
			_ = c.Close()
		}
	}()
	return "http://" + l.Addr().String()
}

// check that a reported values request whose answer quotes a credential in a malformed header line never logs it
func TestReportedHeaderCredentialNotLogged(t *testing.T) {
	aws := "AK" + "IA" + strings.Repeat("Q", 16)
	var log strings.Builder
	in := &Ingest{URL: malformedHeader(t, "key "+aws), cert: &tls.Certificate{}, mutual: &http.Client{}, Now: time.Now,
		Log: slog.New(slog.NewTextHandler(&log, nil)), HasCredential: func(s string) bool { return strings.Contains(s, aws) }}
	in.Reported(context.Background())
	if strings.Contains(log.String(), aws) {
		t.Fatalf("the credential was logged:\n%s", log.String())
	}
	if !strings.Contains(log.String(), "reported values not read") || !strings.Contains(log.String(), "malformed MIME header: missing colon: (what the server sent, left out)") {
		t.Fatalf("want the warning with the plain message:\n%s", log.String())
	}
}

// check that without a credential check an error is left out with a sentence that doesn't claim a credential was seen
func TestErrorTextNoCheck(t *testing.T) {
	got := (&Ingest{}).errorText(errors.New("ingest unreachable"))
	if strings.Contains(got, "ingest unreachable") || strings.Contains(got, "looked like") || !strings.Contains(got, "no credential check") {
		t.Fatalf("errorText without a check = %q", got)
	}
	in := &Ingest{HasCredential: func(s string) bool { return strings.Contains(s, "acme-secret") }}
	if got := in.errorText(errors.New("key acme-secret refused")); !strings.Contains(got, "looked like it held a credential") {
		t.Fatalf("errorText kept what the check knows: %q", got)
	}
}

// check that every quoting prefix cuts what follows it, and text without one is kept
func TestCutQuoted(t *testing.T) {
	for _, p := range quotingPrefixes {
		got := CutQuoted(`Post "https://ingest.acme.test/v1/health": ` + p + `"acme-secret"`)
		if strings.Contains(got, "acme-secret") || !strings.HasSuffix(got, p+"(what the server sent, left out)") {
			t.Errorf("CutQuoted after %q = %q", p, got)
		}
	}
	if got := CutQuoted("dial tcp: connection refused"); got != "dial tcp: connection refused" {
		t.Errorf("CutQuoted changed text with no quote: %q", got)
	}
}

// check that a proxy answering CONNECT with a token for its reason phrase gets none of it into the error or the log
func TestProxyReasonNotKept(t *testing.T) {
	bearer := "Bearer " + "acme" + strings.Repeat("Z", 32)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = c.Write([]byte("HTTP/1.1 403 " + bearer + "\r\nContent-Length: 0\r\n\r\n"))
			_ = c.Close()
		}
	}()
	var log strings.Builder
	in := &Ingest{URL: "https://ingest.acme.test", cert: &tls.Certificate{}, Now: time.Now,
		Log: slog.New(slog.NewTextHandler(&log, nil)), HasCredential: func(string) bool { return false }}
	c := in.newClient(true)
	c.Transport.(*http.Transport).Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: l.Addr().String()})
	in.mutual = c
	_, err = in.ReportHealth(context.Background(), agentprotocol.Health{})
	if err == nil || strings.Contains(err.Error(), "acme"+"ZZZZ") || !strings.Contains(err.Error(), "the proxy answered CONNECT with 403") {
		t.Fatalf("want the fixed proxy error without the reason phrase, got %v", err != nil && !strings.Contains(err.Error(), "acme"+"ZZZZ"))
	}
	in.Reported(context.Background())
	if strings.Contains(log.String(), "acme"+"ZZZZ") || !strings.Contains(log.String(), "the proxy answered CONNECT with 403") {
		t.Fatal("want the fixed proxy error in the log without the reason phrase")
	}
}

// check that a credential across the 200-byte cut of an answer's error field is left out whole, not kept in part
func TestMessageChecksBeforeCut(t *testing.T) {
	token := "acme-secret-" + strings.Repeat("Z", 20)
	in := &Ingest{HasCredential: func(s string) bool { return strings.Contains(s, token) }}
	body := `{"error":"` + strings.Repeat("x", 190) + token + `"}`
	if got := in.message(strings.NewReader(body)); strings.Contains(got, "acme-secret") || !strings.Contains(got, "looked like it held a credential") {
		t.Fatalf("message kept part of the credential: %d bytes", len(got))
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
