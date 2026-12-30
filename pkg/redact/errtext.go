// gives an error an API server, a webhook or the network gave as structure alone, never the free-form text it came with
// an API server's error keeps its HTTP status code, its metav1.Status reason, the kind, group and name its details give and the field paths of its causes, never a cause's message
// a transport error keeps its class, like dial, TLS, timeout or DNS, and the host, never a URL's query, its userinfo or a body
// each name kept still goes through Message, the second layer, and one that isnt a plain name is dropped

package redact

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ErrorClasses are the words ErrorText starts with, the class of the failure, finding.Reason reads them back
var ErrorClasses = []string{
	"forbidden", "unauthorized", "not found", "already exists", "conflict", "expired", "invalid", "bad request",
	"not allowed", "not acceptable", "unsupported media type", "too large", "throttled", "timeout", "internal error",
	"unavailable", "webhook failed", "webhook denied", "conversion failed", "refused", "connection reset", "connection closed",
	"dial", "dns", "tls", "canceled", "other",
}

// ErrorDescriber is an error SetDrift makes that wraps another and says what it is itself, by ErrorText's rules, ErrorText asks it first
type ErrorDescriber interface {
	DescribeError() string
}

// ErrorText takes an error an API server, a webhook or the network gave and gives back its class and structure, never its text
// like forbidden (HTTP 403 Forbidden; secrets db), webhook failed (HTTP 500 InternalError) or timeout (host api.shop.example:443)
// an error it knows nothing of is other, so text it cant vouch for never shows
func ErrorText(err error) string {
	// checking if theres an error at all
	if err == nil {
		return ""
	}
	var d ErrorDescriber
	// checking if its an error of SetDrift's own that says what it is, if so its own words are used
	if errors.As(err, &d) {
		return d.DescribeError()
	}
	var st apierrors.APIStatus
	// checking if its an API server's answer, if so statusText gives its structure, its defined below
	if errors.As(err, &st) {
		return statusText(st.Status())
	}
	// invoking transportText for a Go error from the network, its defined below
	return transportText(err)
}

// Described takes an error and gives back one whose text is ErrorText's, unwrapping to the error itself, so errors.Is and apierrors.IsForbidden still see it
// nil stays nil
func Described(err error) error {
	if err == nil {
		return nil
	}
	return &describedError{err: err}
}

// describedError is what Described gives back
type describedError struct{ err error }

// Error gives ErrorText's text for the error
func (e *describedError) Error() string { return ErrorText(e.err) }

// Unwrap gives back the error itself
func (e *describedError) Unwrap() error { return e.err }

// the plain shapes a kept name must have, anything else is dropped as text from outside
var (
	// a status reason, like Forbidden or InternalError
	plainReason = regexp.MustCompile(`^[A-Za-z]{1,64}$`)
	// a kind, a resource or a group, like secrets or shop.acme.io
	plainKind = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,252}$`)
	// an object's name, like db or system:serviceaccount:shop:web
	plainName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,252}$`)
	// a cause's field path, like spec.containers[0].image
	plainField = regexp.MustCompile(`^[A-Za-z0-9_$.\[\]-]{1,128}$`)
	// a host, a name or an address with its port
	plainHost = regexp.MustCompile(`^\[?[A-Za-z0-9.:-]{1,253}\]?(?::[0-9]{1,5})?$`)
)

// maxCauses caps the causes' field paths ErrorText names
const maxCauses = 5

// keep takes a name from outside and its shape, and gives it back through Message when it has the shape, empty otherwise
func keep(s string, shape *regexp.Regexp) string {
	// checking if it has the shape, if not its dropped
	if !shape.MatchString(s) {
		return ""
	}
	return Message(s)
}

// statusText gives an API server's answer as its class, then its status code, reason, the details' kind, group and name, and the causes' field paths
func statusText(s metav1.Status) string {
	var parts []string
	head := ""
	// checking if theres a status code
	if s.Code != 0 {
		head = "HTTP " + strconv.Itoa(int(s.Code))
	}
	// checking if the reason is a plain word, if so its kept after the code
	if r := keep(string(s.Reason), plainReason); r != "" {
		head = strings.TrimSpace(head + " " + r)
	}
	if head != "" {
		parts = append(parts, head)
	}
	// checking if the details name what it was about, if so its kind, group and name are kept, each only when its a plain name
	if dt := s.Details; dt != nil {
		var what []string
		kind := keep(dt.Kind, plainKind)
		// checking if theres a group, if so its kind.group, as kubectl writes it
		if g := keep(dt.Group, plainKind); g != "" && kind != "" {
			kind += "." + g
		}
		if kind != "" {
			what = append(what, kind)
		}
		if n := keep(dt.Name, plainName); n != "" {
			what = append(what, n)
		}
		if len(what) > 0 {
			parts = append(parts, strings.Join(what, " "))
		}
		var fields []string
		// going through the causes for their field paths, never their messages
		for _, c := range dt.Causes {
			if f := keep(c.Field, plainField); f != "" && !slices.Contains(fields, f) && len(fields) < maxCauses {
				fields = append(fields, f)
			}
		}
		if len(fields) > 0 {
			parts = append(parts, "fields "+strings.Join(fields, ", "))
		}
	}
	// invoking statusClass for the class, its defined below
	out := statusClass(s)
	if len(parts) > 0 {
		out += " (" + strings.Join(parts, "; ") + ")"
	}
	return out
}

// webhookPhrases are the API server's own fixed words that start the message of a webhook's failure, with the class each means
// each has a space in it, which no object's name can, so a name like webhook-certs never reads as one
var webhookPhrases = []struct{ phrase, class string }{
	{"conversion webhook for", "conversion failed"},
	{"failed calling webhook", "webhook failed"},
	{"admission webhook \"", "webhook denied"},
	{"denied the request", "webhook denied"},
}

// statusClass gives the class of an API server's answer, a webhook's failure by the API server's own words for it, which come first, then by its reason, then by its code
// the message is only searched for those fixed words, never kept
func statusClass(s metav1.Status) string {
	m := strings.ToLower(s.Message)
	best, at := "", -1
	// going through the API server's words for a webhook's failure, the first in the message decides
	for _, w := range webhookPhrases {
		if i := strings.Index(m, w.phrase); i >= 0 && (at < 0 || i < at) {
			best, at = w.class, i
		}
	}
	if best != "" {
		return best
	}
	// checking the reason, then the code
	switch s.Reason {
	case metav1.StatusReasonForbidden:
		return "forbidden"
	case metav1.StatusReasonUnauthorized:
		return "unauthorized"
	case metav1.StatusReasonNotFound:
		return "not found"
	case metav1.StatusReasonAlreadyExists:
		return "already exists"
	case metav1.StatusReasonConflict:
		return "conflict"
	case metav1.StatusReasonGone, metav1.StatusReasonExpired:
		return "expired"
	case metav1.StatusReasonInvalid:
		return "invalid"
	case metav1.StatusReasonBadRequest:
		return "bad request"
	case metav1.StatusReasonMethodNotAllowed:
		return "not allowed"
	case metav1.StatusReasonNotAcceptable:
		return "not acceptable"
	case metav1.StatusReasonUnsupportedMediaType:
		return "unsupported media type"
	case metav1.StatusReasonRequestEntityTooLarge:
		return "too large"
	case metav1.StatusReasonTooManyRequests:
		return "throttled"
	case metav1.StatusReasonTimeout, metav1.StatusReasonServerTimeout:
		return "timeout"
	case metav1.StatusReasonServiceUnavailable:
		return "unavailable"
	case metav1.StatusReasonInternalError:
		return "internal error"
	}
	switch s.Code {
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 404:
		return "not found"
	case 408, 504:
		return "timeout"
	case 409:
		return "conflict"
	case 410:
		return "expired"
	case 422:
		return "invalid"
	case 429:
		return "throttled"
	case 500:
		return "internal error"
	case 502, 503:
		return "unavailable"
	}
	return "other"
}

// transportText gives a Go error from the network as its class, and the host when theres one, never a URL's path, query or userinfo, nor a body
func transportText(err error) string {
	class := transportClass(err)
	// invoking host for the host, its defined below
	if h := host(err); h != "" {
		return class + " (host " + h + ")"
	}
	return class
}

// transportClass gives the class of a Go error from the network, a timeout first, as a dial or a TLS handshake can time out too
func transportClass(err error) string {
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
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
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
	return keep(h, plainHost)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
