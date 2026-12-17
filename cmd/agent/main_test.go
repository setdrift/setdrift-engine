// tests the checks on the agent's flags

package main

import "testing"

// check that --ingest-url takes only an https:// base URL with a host and no user or password
func TestCheckIngestURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://ingest.acme.com/":                  true,
		"https://ingest.acme.com:8443":              true,
		"http://ingest.acme.com":                    false,
		"https://":                                  false,
		"https://agent:" + "x" + "@ingest.acme.com": false,
		"https://ingest.acme.com/?a=b":              false,
	} {
		got, err := checkIngestURL(raw)
		if (err == nil) != ok {
			t.Errorf("%q: %v, want ok %v", raw, err, ok)
		}
		if ok && got[len(got)-1] == '/' {
			t.Errorf("%q gave %q, with a trailing slash", raw, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
