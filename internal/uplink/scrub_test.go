// checks the classes a scrubbed error names, what it still answers errors.Is for, and net/http's own log line

package uplink

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/errclass"
)

// check that each kind of failure keeps its class, its sentinel and whether it timed out, and none of the error's text
func TestServerError(t *testing.T) {
	secret := errors.New("acme-secret")
	for _, c := range []struct {
		err     error
		class   string
		is      error
		timeout bool
	}{
		{context.DeadlineExceeded, "context deadline exceeded", context.DeadlineExceeded, true},
		{context.Canceled, "context canceled", context.Canceled, false},
		{proxyStatus(407), "the proxy answered CONNECT with 407", nil, false},
		{&net.DNSError{Name: "acme-secret", Err: "acme-secret"}, "the name didn't resolve", nil, false},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, "connection refused", syscall.ECONNREFUSED, false},
		{&net.OpError{Op: "read", Err: syscall.ECONNRESET}, "connection reset", syscall.ECONNRESET, false},
		{&net.OpError{Op: "write", Err: syscall.EPIPE}, "connection reset", syscall.EPIPE, false},
		{&net.DNSError{IsTimeout: true}, "the name didn't resolve", nil, true},
		{x509.HostnameError{Certificate: &x509.Certificate{DNSNames: []string{"acme-secret"}}}, "x509: the server's certificate is for another name", nil, false},
		{x509.UnknownAuthorityError{}, "x509: certificate signed by unknown authority", nil, false},
		{x509.CertificateInvalidError{Reason: x509.Expired, Detail: "acme-secret"}, "x509: certificate has expired or is not yet valid", nil, false},
		{&tls.CertificateVerificationError{Err: secret}, "x509: the server's certificate couldn't be verified", nil, false},
		{tls.RecordHeaderError{Msg: "acme-secret"}, "the server didn't answer with TLS", nil, false},
		{&net.OpError{Op: "remote error", Err: secret}, "the server ended the TLS connection with an alert", nil, false},
		{io.ErrUnexpectedEOF, "the connection closed early", io.ErrUnexpectedEOF, false},
		{io.EOF, "the connection closed early", io.EOF, false},
		{&net.OpError{Op: "proxyconnect", Err: secret}, "the network connection failed", nil, false},
		{secret, "the request failed, or the answer isn't valid HTTP", nil, false},
	} {
		got := ServerError(&url.Error{Op: "Post", URL: "https://ingest.acme.test/v1/health", Err: c.err})
		if want := `Post ingest.acme.test: ` + c.class; got.Error() != want {
			t.Errorf("got %q, want %q", got, want)
		}
		// checking that errclass.Replace keeps the class, as the uplink's logs and redact.ErrorText print it
		if kept := errclass.Replace(fmt.Errorf("health: %w", got), errclass.Network); kept != "health: "+got.Error() {
			t.Errorf("%s: errclass.Replace gave %q", c.class, kept)
		}
		if c.is != nil && !errors.Is(got, c.is) {
			t.Errorf("%s: lost %v", c.class, c.is)
		}
		var ne net.Error
		if !errors.As(got, &ne) || ne.Timeout() != c.timeout {
			t.Errorf("%s: timeout %v, want %v", c.class, !c.timeout, c.timeout)
		}
		if again := ServerError(got); again != got {
			t.Errorf("%s: rewritten twice: %q", c.class, again)
		}
	}
	if ServerError(nil) != nil {
		t.Error("want nil for nil")
	}
}

// lockedText is a writer two goroutines can use
type lockedText struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *lockedText) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *lockedText) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// check that net/http's log line for bytes a server sends on an idle connection is kept without the bytes
func TestIdleBytesNeverLogged(t *testing.T) {
	// making a client, which puts the filter in front of the standard logger
	c := (&Ingest{}).newClient(false)
	filtered, ok := log.Writer().(answerLog)
	if !ok {
		t.Fatalf("the standard logger isn't filtered: %T", log.Writer())
	}
	var out lockedText
	log.SetOutput(answerLog{&out})
	defer log.SetOutput(filtered)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	answered := make(chan struct{})
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		_, _ = http.ReadRequest(bufio.NewReader(conn))
		_, _ = conn.Write([]byte("HTTP/1.1 204 No Content\r\n\r\n"))
		<-answered
		_, _ = conn.Write([]byte(marker))
	}()
	res, err := c.Get("http://" + l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	close(answered)
	for end := time.Now().Add(30 * time.Second); !strings.Contains(out.String(), "Unsolicited response"); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("net/http logged nothing")
		}
	}
	log.Print("an ordinary line")
	if got := out.String(); strings.Contains(got, marker) || !strings.Contains(got, "what the server sent, left out") || !strings.Contains(got, "an ordinary line") {
		t.Errorf("got %q", got)
	}
}

// check the uplink's log text keeps a request's method, host and class of failure, never a made-up credential in its URL
func TestErrorTextNoURL(t *testing.T) {
	in := &Ingest{HasCredential: func(string) bool { return false }}
	err := &url.Error{Op: "Get", URL: "https://ingest.acme.test/v1/reported?token=made-up-up-1", Err: &net.DNSError{Err: "made-up-up-2", Name: "ingest.acme.test"}}
	if got := in.errorText(err); got != "Get ingest.acme.test: dns" {
		t.Errorf("errorText = %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
