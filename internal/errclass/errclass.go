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
	// checking if the chain ends, errors.Is and errors.As walk it for good otherwise, invoking Bounded, its defined below
	if !Bounded(err) {
		return "other", ""
	}
	return class(err), host(err)
}

// the most of a chain thats walked, how far down it goes and how many errors it holds, past either its taken to have no end, like an error that unwraps to itself
const (
	maxDepth = 64
	maxChain = 10000
)

// Bounded tells if err's chain, through Unwrap and Errors, is within maxDepth and maxChain, ask it before anything walks a chain
func Bounded(err error) bool {
	seen := 0
	var within func(error, int) bool
	within = func(e error, depth int) bool {
		seen++
		if depth > maxDepth || seen > maxChain {
			return false
		}
		kids, _ := wrapped(e)
		for _, k := range kids {
			if !within(k, depth+1) {
				return false
			}
		}
		return true
	}
	return err == nil || within(err, 0)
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
	return URLKept(ue, describe, nil)
}

// URLKept is URL with the check ReplaceKept runs on the words kept of what the request's error wraps
func URLKept(ue *url.Error, describe func(error) (string, bool), check func(string) string) string {
	// checking if the chain ends, before anything walks it
	if !Bounded(ue) {
		return tooDeep(ue)
	}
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
	return out + ": " + ReplaceKept(ue.Err, describe, check)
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
// its ReplaceKept with no check of the words kept, for the gatekeeper and the uplink, which check the whole for a credential after
func Replace(err error, describe func(error) (string, bool)) string {
	return ReplaceKept(err, describe, nil)
}

// ReplaceKept takes an error, a describe func and a check of the words kept, and gives back the error's text with each error in its chain that describe knows replaced by what describe gives, the wording around them kept
// the chain is walked from the outside in, through Unwrap() error, Unwrap() []error, as errors.Join and fmt.Errorf with two %w give, and Errors() []error, as Kubernetes' aggregate gives
// one describe knows isnt walked into, so its own form stands for all it wraps
// an error that wraps none keeps its text only when its type is the standard library's errors.New and fmt.Errorf, a syscall's errno, or one of SetDrift's own that says so with Own, any other is its type alone, like error (textproto.ProtocolError)
// an error that wraps others keeps its words only where the text of what it wraps is found in them, otherwise only the forms of what it wraps are kept
// every piece of words kept, whatever built it, is then made safe by keptText, each URL in it cut to its scheme and host by parsing it, and check run on it, like redact.Message, which takes out what has a credential's shape
func ReplaceKept(err error, describe func(error) (string, bool), check func(string) string) (out string) {
	if err == nil {
		return ""
	}
	// checking if any Error method, or describe or check, panics, if so the error is given as its type alone, as what prints it is a log or a terminal, which must never fail
	defer func() {
		if recover() != nil {
			out = "error (" + typeName(err) + ", its text left out)"
		}
	}()
	// checking if the chain ends, if not the error is named by its type alone
	if !Bounded(err) {
		return tooDeep(err)
	}
	// invoking requestURLs for the URL each request's error carries, a path alone, like /v1?token=x, is only known by it
	k := kept{describe: describe, check: check, urls: requestURLs(err, nil)}
	out, _ = k.form(err)
	return out
}

// kept is what ReplaceKept gives each error's form with
type kept struct {
	describe func(error) (string, bool)
	check    func(string) string
	urls     []string
}

// tooDeep names an error whose chain has no end in sight, by its type alone
func tooDeep(err error) string { return "error (" + typeName(err) + ", its chain too deep, left out)" }

// form gives one error's text by ReplaceKept's rules, and whether its safe whatever is put around it, a form describe gave or an error's type, which check never reads again
func (k kept) form(err error) (string, bool) {
	// checking if describe knows it, if so its not walked into
	if f, ok := k.describe(err); ok {
		return f, true
	}
	kids, list := wrapped(err)
	var forms []string
	var safes []bool
	safe := true
	for _, c := range kids {
		f, ok := k.form(c)
		forms, safes = append(forms, f), append(safes, ok)
		safe = safe && ok
	}
	// checking if its a list, like Kubernetes' aggregate, if so its the forms of its errors in brackets, as the aggregate writes them
	if list {
		return "[" + strings.Join(forms, ", ") + "]", safe
	}
	// checking if it wraps none, if so its text is kept only when its words
	if len(kids) == 0 {
		if words(err) {
			return k.text(err.Error()), false
		}
		return "error (" + typeName(err) + ")", true
	}
	msg := err.Error()
	// invoking spans for where each error it wraps has its text in the whole, so only the words around them are made safe and each form put in its place, its defined below
	at, ok := spans(msg, kids)
	if !ok {
		return strings.Join(forms, "; "), safe
	}
	// invoking boundary for a word that isnt in the text or any form, its defined below
	brk := boundary(msg, forms)
	var out, seg strings.Builder
	// flush makes the words gathered safe as one, then puts them in the text
	flush := func() {
		out.WriteString(k.lines(seg.String(), brk))
		seg.Reset()
	}
	last := 0
	// going through the places in order, the words before each then the form of the error found there
	// the words and each form of words are made safe together, so check reads a credential split across an error and what it wraps, like password=%w or https://user:%w@host, as one
	// a safe form isnt read again, the words before it are made safe on their own, so a key before it, like the token of getting a token: %w, never takes it
	for _, sp := range at {
		piece := msg[last:sp.start]
		last = sp.end
		seg.WriteString(piece)
		f := forms[sp.kid]
		// checking if the form is safe, if so its put in as it is after the words before it are made safe
		if safes[sp.kid] {
			flush()
			// checking if the words end in what check put for a credential, if so a space keeps the form from gluing to it
			if s := out.String(); strings.HasSuffix(s, Placeholder) {
				out.WriteString(" ")
			}
			out.WriteString(f)
			continue
		}
		// checking if the words end in a space, like reading x: %w, if so the form starts a line of its own, so a credential's key before it, which takes the rest of its line, doesnt take the form, while a key with nothing after it, like password: %w, still takes it, as its value on the next line
		// words ending in anything else run on into the form, like https://user:%w@host or password=%w, so check reads them as one
		if piece != "" && strings.ContainsRune(" \t", rune(piece[len(piece)-1])) {
			seg.WriteString("\n" + brk)
		}
		seg.WriteString(f)
	}
	seg.WriteString(msg[last:])
	flush()
	return out.String(), false
}

// lines makes words safe by text, then takes out each line brk put in, a space put back where check took the one that ended the words, so a form never glues to what check put for a credential, like token=SETDRIFT_REDACTED boom
func (k kept) lines(s, brk string) string {
	out := k.text(s)
	for {
		i := strings.Index(out, "\n"+brk)
		if i < 0 {
			break
		}
		sep := ""
		if i > 0 && out[i-1] != ' ' && out[i-1] != '\t' {
			sep = " "
		}
		out = out[:i] + sep + out[i+1+len(brk):]
	}
	return strings.ReplaceAll(out, brk, "")
}

// Placeholder is what check puts for a credential, redact.Placeholder, so a form put after one is kept apart from it
const Placeholder = "SETDRIFT_REDACTED"

// boundary gives a word of letters alone that isnt in msg or any form, to mark where a line was put in
func boundary(msg string, forms []string) string {
	b := "setdriftline"
	for strings.Contains(msg, b) || slices.ContainsFunc(forms, func(f string) bool { return strings.Contains(f, b) }) {
		b += "x"
	}
	return b
}

// span is where one wrapped error's text is in the whole, by byte offsets
type span struct{ start, end, kid int }

// spans gives where each wrapped error's text is in msg, in order, ok only when every one with text is found
// each place is found in msg as it is, never by a mark put in it, so no text, a NUL, a digit or anything else, can stand for another's place, and an error found inside another's place isnt found again there
func spans(msg string, kids []error) ([]span, bool) {
	var at []span
	// free gives the first place from from on where t is in msg that no place found holds, -1 when theres none
	free := func(t string, from int) int {
		for from <= len(msg)-len(t) {
			j := strings.Index(msg[from:], t)
			if j < 0 {
				return -1
			}
			start, end := from+j, from+j+len(t)
			// checking if a place found holds it, if so its looked for after that place
			if k := slices.IndexFunc(at, func(o span) bool { return start < o.end && o.start < end }); k >= 0 {
				from = at[k].end
				continue
			}
			return start
		}
		return -1
	}
	// going through each error it wraps for the first place its text is, each needs one, so two with the same text each get one, like fmt.Errorf("%w and %w", err, err)
	for i, c := range kids {
		ct := c.Error()
		if ct == "" {
			continue
		}
		j := free(ct, 0)
		if j < 0 {
			return nil, false
		}
		at = append(at, span{j, j + len(ct), i})
	}
	// going through each again for any other place its text is, as an error can quote what it wraps twice
	for i, c := range kids {
		ct := c.Error()
		for j := free(ct, 0); ct != "" && j >= 0; j = free(ct, j+len(ct)) {
			at = append(at, span{j, j + len(ct), i})
		}
	}
	slices.SortFunc(at, func(a, b span) int { return a.start - b.start })
	return at, true
}

// text makes words kept safe, each request URL known only by its path taken out, each URL in it cut to its scheme and host, then check run on it
func (k kept) text(s string) string {
	if s == "" {
		return s
	}
	// going through each request URL in the chain, quoted as net/http quotes it, a path alone is only found this way
	for _, u := range k.urls {
		s = strings.ReplaceAll(s, strconv.Quote(u), shownURL(u))
	}
	// invoking cutURLs for each URL with a scheme, its defined below
	s = cutURLs(s)
	if k.check != nil {
		s = k.check(s)
	}
	return s
}

// anyURL is the shape of a URL with a scheme in words, up to a space, a quote or a bracket
var anyURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]{0,15}://[^\s"'<>]*`)

// cutURLs takes words and gives them back with each URL in them cut to its scheme and host, never its path, query or userinfo, by parsing it, so a URL put in words, masked or escaped, is cut whatever built it
// one that doesnt parse, or whose host isnt a plain one, is left out
func cutURLs(s string) string {
	return anyURL.ReplaceAllStringFunc(s, func(raw string) string {
		// the punctuation words put after a URL, like the colon of "get <url>: ..." isnt part of it
		trimmed := strings.TrimRight(raw, ".,;:)]}")
		tail := raw[len(trimmed):]
		u, err := url.Parse(trimmed)
		if err != nil || !plainHost.MatchString(u.Host) {
			return "(a URL, left out)" + tail
		}
		return u.Scheme + "://" + u.Host + tail
	})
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
	// errors.New's, and fmt.Errorf's, a wrapper whose %w got nil or a non-error is a leaf, its text the format's words with fmt's own %!w(<nil>), as words as fmt.Errorf with no %w, which gives errors.New's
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
