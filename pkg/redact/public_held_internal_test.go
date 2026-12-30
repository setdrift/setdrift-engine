// checks that the credential patterns heldWhy runs on the text a proof held look past a locator naming a certificate or CRL file, and only that

package redact

import "testing"

// check that a URL to a certificate, chain or CRL file is no token in held text, and a token in any other URL's path, or a credential beside a locator, still is one
func TestHeldWhyLocators(t *testing.T) {
	m := "AcmeCodSigPCA2026_2026-01-08"
	token := "Qz7" + "kR2vXw9LmT4pYb8NcJ5sHd3FgA6eUq1Zo"
	cases := map[string]string{
		"an issuer's certificate":   "http://pki.acme.example.com/pkiops/certs/" + m + ".crt\nshop",
		"an issuer's chain":         "http://pki.acme.example.com/certs/AcmeRootCertAuth2026G2.p7c",
		"a CRL":                     "http://pki.acme.example.com/pkiops/crl/" + m + ".CRL",
		"a token in a path":         "https://shop.acme.example.com/hooks/" + token,
		"a key id beside a locator": "http://pki.acme.example.com/certs/" + m + ".crt\nAKIA" + "QZ7RK2VXW9LMT4PY",
	}
	want := map[string]string{
		"a token in a path":         urlPathWhy,
		"a key id beside a locator": "an AWS access key",
	}
	for name, held := range cases {
		if got := heldWhy(held); got != want[name] {
			t.Errorf("%s: heldWhy gave %q, want %q", name, got, want[name])
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
