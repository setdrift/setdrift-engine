package uplink

import (
	"net"
	"net/url"
	"testing"
)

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
