package errclass

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"
	"testing"
)

// mangled is an error whose text changes what it wraps, so the wrapped error's text isnt found in it
type mangled struct{ err error }

func (m mangled) Error() string { return "SENT: " + strings.ToUpper(m.err.Error()) }
func (m mangled) Unwrap() error { return m.err }

// sent is an error of a type Replace doesnt know, whose text is what was sent
type sent string

func (s sent) Error() string { return "reading: " + string(s) }

// list is a list of errors by Errors() []error, as Kubernetes' aggregate is
type list []error

func (l list) Error() string {
	var parts []string
	for _, e := range l {
		parts = append(parts, e.Error())
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
func (l list) Errors() []error { return l }

// own is an error of SetDrift's own that says so
type own struct{}

func (own) Error() string { return "our own words in a type" }
func (own) OwnText()      {}

// check Replace keeps SetDrift's own wording and puts each network error in it in Text's form, and keeps only the forms when one's text is lost to a %v wrap
// and a request's error keeps the client's own words, like a malformed header, for CutQuoted to cut after
func TestReplace(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443}, Err: errors.New("made-up-1")}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"wrapped":      {fmt.Errorf("sending: %w", dial), "sending: dial (host 10.0.0.1:443)"},
		"joined":       {errors.Join(errors.New("first"), fmt.Errorf("second: %w", context.DeadlineExceeded)), "first\nsecond: timeout"},
		"lost":         {mangled{dial}, "dial (host 10.0.0.1:443)"},
		"url":          {&url.Error{Op: "Get", URL: "https://u:made-up-2" + "@" + "ingest.acme.test/?q=made-up-3", Err: errors.New("malformed MIME header")}, "Get ingest.acme.test: malformed MIME header"},
		"url dial":     {&url.Error{Op: "Get", URL: "https://ingest.acme.test/?q=made-up-4", Err: dial}, "Get ingest.acme.test: dial"},
		"plain":        {errors.New("our own words"), "our own words"},
		"unknown leaf": {sent("token=made-up-5"), "error (errclass.sent)"},
		"unknown wrap": {fmt.Errorf("x: %w", mangled{sent("token=made-up-6")}), "x: error (errclass.sent)"},
		"list":         {list{errors.New("first"), sent("token=made-up-7")}, "[first, error (errclass.sent)]"},
		"both halves":  {fmt.Errorf("a: %w, b: %w", sent("token=made-up-8"), dial), "a: error (errclass.sent), b: dial (host 10.0.0.1:443)"},
		"join halves":  {errors.Join(sent("token=made-up-9"), fmt.Errorf("b: %w", sent("token=made-up-10"))), "error (errclass.sent)\nb: error (errclass.sent)"},
		"outer url":    {fmt.Errorf("get %s: %w", "https://u:made-up-11"+"@"+"ingest.acme.test/v1?token=made-up-12", &url.Error{Op: "Get", URL: "https://u:made-up-11" + "@" + "ingest.acme.test/v1?token=made-up-12", Err: dial}), "get https://ingest.acme.test: Get ingest.acme.test: dial"},
		"outer quoted": {fmt.Errorf("get %q: %w", "/v1?token=made-up-13", &url.Error{Op: "Get", URL: "/v1?token=made-up-13", Err: dial}), "get (a URL, left out): Get: dial"},
		"own":          {own{}, "our own words in a type"},
		"errno":        {fmt.Errorf("reading: %w", syscall.ENOENT), "reading: no such file or directory"},
		"odd op":       {&url.Error{Op: "Get?token=made-up-15", URL: "https://ingest.acme.test/", Err: dial}, "request ingest.acme.test: dial"},
	} {
		got := Replace(c.err, Network)
		if got != c.want {
			t.Errorf("%s: Replace = %q, want %q", name, got, c.want)
		}
		if strings.Contains(got, "made-up") {
			t.Errorf("%s: a made-up value kept: %q", name, got)
		}
	}
	// checking URL alone, before Replace takes the URL out of the whole, names the host and never the rest
	if got := URL(&url.Error{Op: "Get", URL: "https://ingest.acme.test/v1?token=made-up-14", Err: dial}, Network); got != "Get ingest.acme.test: dial" {
		t.Errorf("URL = %q", got)
	}
	// checking a URL whose host isnt a plain one is left out whole
	if got := Replace(errors.New("get https://exa_mple.test/x?q=made-up-16: boom"), Network); got != "get (a URL, left out): boom" {
		t.Errorf("odd host: %q", got)
	}
	if Replace(nil, Network) != "" {
		t.Error("Replace(nil) isnt empty")
	}
}

// ownWrap is an error of SetDrift's own that wraps one, its text that one's
type ownWrap struct{ err error }

func (o *ownWrap) Error() string { return o.err.Error() }
func (o *ownWrap) Unwrap() error { return o.err }

// twice is an error that quotes what it wraps twice
type twice struct{ err error }

func (t twice) Error() string { return "got " + t.err.Error() + ", again " + t.err.Error() }
func (t twice) Unwrap() error { return t.err }

// panics is an error whose Error method panics, like a typed nil a library gives back
type panics struct{}

func (*panics) Error() string { panic("boom") }

// check the text around a wrapped error is told from it by where the error's text is, never by a mark in the text, so a NUL, a digit or a mark's own shape in either never takes another's place or panics
// and an Error method that panics gives the error's type, never a panic on the logging path
func TestReplaceMarks(t *testing.T) {
	inner := errors.New("boom")
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"nul mark":       {fmt.Errorf("x \x0099\x00 %w", inner), "x \x0099\x00 boom"},
		"nul zero":       {fmt.Errorf("a \x000\x00 %w", inner), "a \x000\x00 boom"},
		"digit kid":      {fmt.Errorf("%w %w", errors.New("x"), errors.New("0")), "x 0"},
		"kid in kid":     {fmt.Errorf("%w then %w", errors.New("abc"), errors.New("b")), "abc then b"},
		"same twice":     {fmt.Errorf("%w and %w", inner, inner), "boom and boom"},
		"line word":      {fmt.Errorf("setdriftline %w", inner), "setdriftline boom"},
		"nil %w":         {fmt.Errorf("x %w", nil), "x %!w(<nil>)"},
		"quoted twice":   {twice{sent("token=made-up-q1")}, "got error (errclass.sent), again error (errclass.sent)"},
		"nil %w wrapped": {fmt.Errorf("y: %w", fmt.Errorf("x %w", nil)), "y: x %!w(<nil>)"},
		"panics":         {(*panics)(nil), "error (errclass.panics)"},
		"panics wrapped": {&ownWrap{(*panics)(nil)}, "error (errclass.ownWrap, its text left out)"},
	} {
		if got := ReplaceKept(c.err, Network, func(s string) string { return s }); got != c.want {
			t.Errorf("%s: ReplaceKept = %q, want %q", name, got, c.want)
		}
	}
}

// check ReplaceKept never panics and never gives a NUL it wasnt given, whatever the text around and in what it wraps
func FuzzReplaceKept(f *testing.F) {
	for _, s := range []string{"x \x0099\x00 ", "\x000\x00", "0", "\x00", "setdriftline", "%!w(<nil>)"} {
		f.Add(s, "boom")
	}
	f.Fuzz(func(t *testing.T, outer, inner string) {
		for _, err := range []error{
			fmt.Errorf(strings.ReplaceAll(outer, "%", "%%")+"%w", errors.New(inner)),
			fmt.Errorf("%w"+strings.ReplaceAll(outer, "%", "%%")+"%w", errors.New(inner), errors.New(outer)),
			fmt.Errorf("%w: %w", errors.New(outer), fmt.Errorf("%s %w", inner, errors.New(outer))),
		} {
			got := ReplaceKept(err, Network, func(s string) string { return s })
			if strings.ContainsRune(got, 0) && !strings.ContainsRune(outer+inner, 0) || strings.Contains(got, "setdriftline") && !strings.Contains(outer+inner, "setdriftline") {
				t.Fatalf("ReplaceKept = %q", got)
			}
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
