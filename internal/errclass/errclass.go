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
	"reflect"
	"regexp"
	"slices"
	"strconv"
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

// Own is an error type of SetDrift's own whose text is its own words and the text of the errors it wraps, so Replace keeps its words and walks into what it wraps
// a type says so only when its text holds nothing from outside but what it wraps, an error that quotes an answer, a body or a URL in its own text isnt one
type Own interface {
	error
	OwnText()
}

// Replace takes an error and a describe func and gives back the error's text with each error in its chain that describe knows replaced by what describe gives, the wording around them kept
// the chain is walked from the outside in, through Unwrap() error, Unwrap() []error, as errors.Join and fmt.Errorf with two %w give, and Errors() []error, as Kubernetes' aggregate gives
// one describe knows isnt walked into, so its own form stands for all it wraps
// only text known to be words, not what was sent, is kept, the standard library's errors.New and fmt.Errorf, a syscall's errno, and SetDrift's own errors that say so with Own
// an error of any other type that wraps none is its type alone, like error (textproto.ProtocolError), and one that wraps others keeps its words only where the text of what it wraps is found in them
// when the text of one it wraps isnt found in its text, as when it was wrapped with %v, its words go, and only the forms of what it wraps are kept, so that text never shows
// and each request URL a url.Error in the chain carries is taken out of the whole wherever it shows, quoted or not, as fmt.Errorf("get %s: %w", u, err) puts it in the words around it
func Replace(err error, describe func(error) (string, bool)) string {
	if err == nil {
		return ""
	}
	out := form(err, describe)
	// going through each request URL in the chain, the longest first, so one that holds another is taken out whole
	urls := requestURLs(err, nil)
	slices.SortFunc(urls, func(a, b string) int { return len(b) - len(a) })
	for _, u := range urls {
		out = strings.ReplaceAll(out, strconv.Quote(u), shownURL(u))
		// checking if its a whole URL, with its scheme, if so its taken out unquoted too, a bare path like / could be any words
		if strings.Contains(u, "://") {
			out = strings.ReplaceAll(out, u, shownURL(u))
		}
	}
	return out
}

// form gives one error's text by Replace's rules
func form(err error, describe func(error) (string, bool)) string {
	// checking if describe knows it, if so its not walked into
	if f, ok := describe(err); ok {
		return f
	}
	kids, list := wrapped(err)
	var forms []string
	for _, k := range kids {
		forms = append(forms, form(k, describe))
	}
	// checking if its a list, like Kubernetes' aggregate, if so its the forms of its errors in brackets, as the aggregate writes them
	if list {
		return "[" + strings.Join(forms, ", ") + "]"
	}
	// checking if it wraps none, if so its text is kept only when its words
	if len(kids) == 0 {
		if words(err) {
			return err.Error()
		}
		return "error (" + typeName(err) + ")"
	}
	msg := err.Error()
	// going through each error it wraps, replacing its text in the whole with its form
	for i, k := range kids {
		kt := k.Error()
		if kt == "" || kt == forms[i] {
			continue
		}
		if !strings.Contains(msg, kt) {
			return strings.Join(forms, "; ")
		}
		msg = strings.ReplaceAll(msg, kt, forms[i])
	}
	return msg
}

// wrapped gives the errors err wraps, and whether its a list of them by Errors() []error
func wrapped(err error) ([]error, bool) {
	var kids []error
	list := false
	switch u := err.(type) {
	case interface{ Unwrap() []error }:
		kids = u.Unwrap()
	case interface{ Unwrap() error }:
		kids = []error{u.Unwrap()}
	case interface{ Errors() []error }:
		kids, list = u.Errors(), true
	}
	return slices.DeleteFunc(kids, func(e error) bool { return e == nil }), list
}

// words tells if an error that wraps none has text known to be words, not what was sent
func words(err error) bool {
	if _, ok := err.(Own); ok {
		return true
	}
	if _, ok := err.(syscall.Errno); ok {
		return true
	}
	t := reflect.TypeOf(err)
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t.PkgPath() == "errors" || t.PkgPath() == "fmt"
}

// typeName gives an error's type as package.Type, without the pointer
func typeName(err error) string {
	return strings.TrimPrefix(reflect.TypeOf(err).String(), "*")
}

// requestURLs adds the URL of each url.Error in err's chain to urls
func requestURLs(err error, urls []string) []string {
	if err == nil {
		return urls
	}
	if ue, ok := err.(*url.Error); ok && ue.URL != "" {
		urls = append(urls, ue.URL)
	}
	kids, _ := wrapped(err)
	for _, k := range kids {
		urls = requestURLs(k, urls)
	}
	return urls
}

// shownURL gives what stands for a request URL in the text, its host when its a plain one, never its path, query or userinfo
func shownURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && plainHost.MatchString(u.Host) {
		return u.Host
	}
	return "(a URL, left out)"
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
