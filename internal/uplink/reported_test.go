// a reported values request whose error quotes a credential ingest sent never logs it

package uplink

import (
	"bufio"
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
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
	if !strings.Contains(log.String(), "reported values not read") || !strings.Contains(log.String(), "looked like it held a credential") {
		t.Fatalf("want the warning with the plain message:\n%s", log.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
