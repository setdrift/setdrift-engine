// gives a request's error in SetDrift's own words, so no byte a server or a proxy sent reaches a log, health or the terminal
// once pkg/redact's Scrub (#520) is on main with this, the two fold together: this names the class, Scrub stays for text SetDrift doesn't write

package uplink

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/url"
	"slices"
	"sync"
	"syscall"
)

// sentinels are the errors a scrubbed error still answers errors.Is for, none of them holds text from outside
var sentinels = []error{context.DeadlineExceeded, context.Canceled, io.EOF, io.ErrUnexpectedEOF, syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.EPIPE}

// scrubbed is an error rewritten in SetDrift's own words, it keeps only the sentinels and whether it was a timeout, never the error it came from
type scrubbed struct {
	text    string
	is      []error
	timeout bool
}

func (e *scrubbed) Error() string   { return e.text }
func (e *scrubbed) Unwrap() []error { return e.is }
func (e *scrubbed) Timeout() bool   { return e.timeout }
func (e *scrubbed) Temporary() bool { return false }

// ServerError takes a request's error and gives back its method, the URL asked for and a named class, nil for nil
// net/http, textproto, http2, tls and x509 quote status lines, headers, trailers, GOAWAY data and certificate names in their errors, so none of their text is kept
// the URL is kept, so its only for a client that follows no redirect, one that does takes ErrorClass instead
func ServerError(err error) error {
	if err == nil {
		return nil
	}
	var done *scrubbed
	if errors.As(err, &done) {
		return err
	}
	out := &scrubbed{text: ErrorClass(err)}
	var ue *url.Error
	if errors.As(err, &ue) {
		out.text = fmt.Sprintf("%s %q: %s", ue.Op, ue.URL, out.text)
	}
	for _, s := range sentinels {
		if errors.Is(err, s) {
			out.is = append(out.is, s)
		}
	}
	var ne net.Error
	out.timeout = errors.As(err, &ne) && ne.Timeout()
	return out
}

// ErrorClass names what kind of failure a request's error is, in words SetDrift wrote
func ErrorClass(err error) string {
	var (
		proxy    proxyStatus
		dns      *net.DNSError
		ne       net.Error
		op       *net.OpError
		host     x509.HostnameError
		unknown  x509.UnknownAuthorityError
		invalid  x509.CertificateInvalidError
		unproven *tls.CertificateVerificationError
		record   tls.RecordHeaderError
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded.Error()
	case errors.Is(err, context.Canceled):
		return context.Canceled.Error()
	case errors.As(err, &proxy):
		return proxy.Error()
	case errors.As(err, &dns):
		return "the name didn't resolve"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "connection reset"
	case errors.As(err, &ne) && ne.Timeout():
		return "timed out"
	case errors.As(err, &host):
		return "x509: the server's certificate is for another name"
	case errors.As(err, &unknown):
		return "x509: certificate signed by unknown authority"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		return "x509: certificate has expired or is not yet valid"
	case errors.As(err, &invalid), errors.As(err, &unproven):
		return "x509: the server's certificate couldn't be verified"
	case errors.As(err, &record):
		return "the server didn't answer with TLS"
	case errors.As(err, &op) && op.Op == "remote error":
		return "the server ended the TLS connection with an alert"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the connection closed early"
	case errors.As(err, &op):
		return "the network connection failed"
	}
	return "the request failed, or the answer isn't valid HTTP"
}

// proxyStatus is a proxy's CONNECT answer other than 200, only its status code
type proxyStatus int

func (s proxyStatus) Error() string { return fmt.Sprintf("the proxy answered CONNECT with %d", int(s)) }

// idleBytes is what net/http logs, with the bytes quoted, when a server or a proxy sends on a connection with no request on it
var idleBytes = []byte("Unsolicited response received on idle HTTP channel")

// answerLog passes the standard logger's lines on, but for the one that quotes a server's bytes
type answerLog struct{ w io.Writer }

func (l answerLog) Write(p []byte) (int, error) {
	if !bytes.Contains(p, idleBytes) {
		return l.w.Write(p)
	}
	_, err := l.w.Write(append(slices.Clip(idleBytes), " (what the server sent, left out)\n"...))
	return len(p), err
}

// scrubLog puts answerLog in front of the standard logger once, net/http has no other way to set where that line goes
var scrubLog = sync.OnceFunc(func() { log.SetOutput(answerLog{log.Writer()}) })

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
