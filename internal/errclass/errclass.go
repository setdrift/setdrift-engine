// Package errclass classes a Go error from the network, dial, TLS, DNS or timeout, with the host it names, from the standard library alone
// so the gatekeeper and the uplink, which import no Kubernetes client and not the collector's redactor, put a transport error in the same form pkg/redact does
// and Replace puts each error of a chain that a describe func knows in its form, keeping the wording around it
package errclass

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"regexp"
	"strings"
	"syscall"
)

// Transport takes an error and gives back the class of the network failure in it, other when there is none, and the host it names, empty when none does
// never a URL's path, query or userinfo, nor a body
func Transport(err error) (string, string) {
	return class(err), host(err)
}

// IsTransport tells if err is itself a Go error from the network, a dial's, a lookup's or a certificate's, or a context's deadline, a URL's error is told apart by URL
func IsTransport(err error) bool {
	switch err.(type) {
	case *net.OpError, *net.DNSError, x509.UnknownAuthorityError, x509.HostnameError, x509.CertificateInvalidError, *tls.CertificateVerificationError, tls.RecordHeaderError:
		return true
	}
	return err == context.DeadlineExceeded || err == context.Canceled
}

// Text gives a Go error from the network as its class, and the host when its a plain one, like timeout (host api.shop.example:443)
func Text(err error) string {
	c, h := Transport(err)
	// checking if theres a host with a plain shape, if so its kept
	if plainHost.MatchString(h) {
		return c + " (host " + h + ")"
	}
	return c
}

// plainHost is the shape of a host Text keeps, a name or an address with its port
var plainHost = regexp.MustCompile(`^\[?[A-Za-z0-9.:-]{1,253}\]?(?::[0-9]{1,5})?$`)

// Network is a describe func for Replace that knows Go errors from the network alone, in Text's form, and a URL's error by URL
func Network(err error) (string, bool) {
	// checking if its a URL's error, if so URL gives it, with what it wraps
	if ue, ok := err.(*url.Error); ok {
		return URL(ue, Network), true
	}
	if !IsTransport(err) {
		return "", false
	}
	return Text(err), true
}

// URL takes a request's error and a describe func, and gives back the request's method and host, never the rest of its URL, then what it wraps by Replace with describe
// a failure of the network in it, like a refused dial, is in Text's form, and one of the client's own, like a malformed header or a proxy's refusal, keeps its words
func URL(ue *url.Error, describe func(error) (string, bool)) string {
	out := "request"
	// checking if the method is a plain word, if so it names the request
	if plainWord.MatchString(ue.Op) {
		out = ue.Op
	}
	// checking if the URL parses with a plain host, if so its named
	if u, err := url.Parse(ue.URL); err == nil && plainHost.MatchString(u.Host) {
		out += " " + u.Host
	}
	// checking if it wraps a network failure itself, if so its class says what failed
	if IsTransport(ue.Err) || errors.Is(ue.Err, context.DeadlineExceeded) {
		return out + ": " + class(ue.Err)
	}
	return out + ": " + Replace(ue.Err, describe)
}

// plainWord is the shape of a request's method URL keeps
var plainWord = regexp.MustCompile(`^[A-Za-z]{1,16}$`)

// Replace takes an error and a describe func and gives back the error's text with each error in its chain that describe knows replaced by what describe gives, the wording around them kept
// the chain is walked from the outside in, and one describe knows isnt walked into, so its own form stands for all it wraps
// when the text of one isnt found in the whole, as when it was wrapped with %v, the whole goes, and only what describe gives for each is kept, so its text never shows
func Replace(err error, describe func(error) (string, bool)) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	var known [][2]string
	// invoking walk to find each error describe knows, its defined below
	walk(err, describe, &known)
	var forms []string
	lost := false
	// going through each one found, replacing its text in the whole
	for _, k := range known {
		forms = append(forms, k[1])
		if k[0] == "" || k[0] == k[1] {
			continue
		}
		if !strings.Contains(msg, k[0]) {
			lost = true
			continue
		}
		msg = strings.ReplaceAll(msg, k[0], k[1])
	}
	// checking if one's text couldnt be found, if so only the forms are kept
	if lost {
		return strings.Join(forms, "; ")
	}
	return msg
}

// walk takes an error and adds to known its text and form when describe knows it, otherwise walks into what it wraps, one error or several
func walk(err error, describe func(error) (string, bool), known *[][2]string) {
	if err == nil {
		return
	}
	// checking if describe knows it, if so its not walked into
	if form, ok := describe(err); ok {
		*known = append(*known, [2]string{err.Error(), form})
		return
	}
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		for _, e := range u.Unwrap() {
			walk(e, describe, known)
		}
	case interface{ Unwrap() error }:
		walk(u.Unwrap(), describe, known)
	}
}

// class gives the class of a Go error from the network, a timeout first, as a dial or a TLS handshake can time out too
func class(err error) string {
	var dns *net.DNSError
	var ne net.Error
	var op *net.OpError
	var unknownCA x509.UnknownAuthorityError
	var badHost x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verify *tls.CertificateVerificationError
	var header tls.RecordHeaderError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &unknownCA), errors.As(err, &badHost), errors.As(err, &invalid), errors.As(err, &verify), errors.As(err, &header):
		return "tls"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE):
		return "connection reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed"
	case errors.As(err, &op) && op.Op == "dial":
		return "dial"
	}
	return "other"
}

// host gives the host a Go error from the network names, a URL's host and port alone, a dial's address or the name a lookup failed for
func host(err error) string {
	var ue *url.Error
	var dns *net.DNSError
	var op *net.OpError
	h := ""
	// checking which error names the host, the URL first, as its the name the request was sent to
	switch {
	case errors.As(err, &ue):
		// a URL that doesnt parse names no host, its text isnt kept
		if u, perr := url.Parse(ue.URL); perr == nil {
			h = u.Host
		}
	case errors.As(err, &dns):
		h = dns.Name
	case errors.As(err, &op) && op.Addr != nil:
		h = op.Addr.String()
	}
	return h
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
