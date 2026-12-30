// gives a request's error in SetDrift's own words, so no byte a server or a proxy sent reaches a log, health or the terminal
// a scrubbed error is SetDrift's own text to errclass.Replace, so the uplink's logs and redact.ErrorText keep its class rather than its type alone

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

	"setdrift.io/setdrift-engine/internal/errclass"
)

// sentinels are the errors a scrubbed error still answers errors.Is for, none of them holds text from outside
var sentinels = []error{context.DeadlineExceeded, context.Canceled, io.EOF, io.ErrUnexpectedEOF, syscall.ECONNREFUSED, syscall.ECONNRESET, syscall.EPIPE}

// scrubbed is an error rewritten in SetDrift's own words, it keeps only the sentinels and whether it was a timeout, never the error it came from
// it answers errors.Is for its sentinels by Is rather than Unwrap, so errclass.Replace takes it as one error of SetDrift's own words, not a wrapper of texts it doesn't hold
type scrubbed struct {
	text    string
	is      []error
	timeout bool
}

func (e *scrubbed) Error() string { return e.text }

// Is tells if target is one of the sentinels it keeps
func (e *scrubbed) Is(target error) bool {
	for _, s := range e.is {
		if s == target {
			return true
		}
	}
	return false
}

func (e *scrubbed) Timeout() bool   { return e.timeout }
func (e *scrubbed) Temporary() bool { return false }

// OwnText says the error's text is SetDrift's own words, a request's method and host and a class this file wrote, so errclass.Replace keeps it
func (e *scrubbed) OwnText() {}

// ServerError takes a request's error and gives back its method, the host asked and a named class, nil for nil
// net/http, textproto, http2, tls and x509 quote status lines, headers, trailers, GOAWAY data and certificate names in their errors, so none of their text is kept
// the host is kept, so its only for a client that follows no redirect, one that does takes ErrorClass instead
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
		// invoking errclass.URL for the method and the host alone, never the URL's path, query or userinfo, with the class for what the request's error wraps, its defined in internal/errclass/errclass.go
		named := *ue
		named.Err = errors.New(out.text)
		out.text = errclass.URL(&named, errclass.Network)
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
		return "context deadline exceeded"
	case errors.Is(err, context.Canceled):
		return "context canceled"
	case errors.As(err, &proxy):
		return fmt.Sprintf("the proxy answered CONNECT with %d", int(proxy))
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
