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

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
