package errclass

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"
)

// mangled is an error whose text changes what it wraps, so the wrapped error's text isnt found in it
type mangled struct{ err error }

func (m mangled) Error() string { return "SENT: " + strings.ToUpper(m.err.Error()) }
func (m mangled) Unwrap() error { return m.err }

// check Replace keeps SetDrift's own wording and puts each network error in it in Text's form, and keeps only the forms when one's text is lost to a %v wrap
// and a request's error keeps the client's own words, like a malformed header, for CutQuoted to cut after
func TestReplace(t *testing.T) {
	dial := &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.IPv4(10, 0, 0, 1), Port: 443}, Err: errors.New("made-up-1")}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"wrapped":  {fmt.Errorf("sending: %w", dial), "sending: dial (host 10.0.0.1:443)"},
		"joined":   {errors.Join(errors.New("first"), fmt.Errorf("second: %w", context.DeadlineExceeded)), "first\nsecond: timeout"},
		"lost":     {mangled{dial}, "dial (host 10.0.0.1:443)"},
		"url":      {&url.Error{Op: "Get", URL: "https://u:made-up-2" + "@" + "ingest.acme.test/?q=made-up-3", Err: errors.New("malformed MIME header")}, "Get ingest.acme.test: malformed MIME header"},
		"url dial": {&url.Error{Op: "Get", URL: "https://ingest.acme.test/?q=made-up-4", Err: dial}, "Get ingest.acme.test: dial"},
		"plain":    {errors.New("our own words"), "our own words"},
	} {
		if got := Replace(c.err, Network); got != c.want {
			t.Errorf("%s: Replace = %q, want %q", name, got, c.want)
		}
	}
	if Replace(nil, Network) != "" {
		t.Error("Replace(nil) isnt empty")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
