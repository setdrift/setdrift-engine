// checks that the credential patterns heldWhy runs on the text a proof held keep a locator naming a CA's certificate or CRL file

package redact

import "testing"

// check that a certificate, chain or CRL file named like a CA is public in held text, any other file name is judged as any URL is, and a credential beside a locator is found
func TestHeldWhyLocators(t *testing.T) {
	m := "AcmeCodSigPCA2026_2026-01-08"
	token := "Qz7" + "kR2vXw9LmT4pYb8NcJ5sHd3FgA6eUq1Zo"
	cases := map[string]string{
		"an issuer's certificate":   "http://pki.acme.example.com/pkiops/certs/" + m + ".crt\nshop",
		"an issuer's chain":         "http://pki.acme.example.com/certs/AcmeRootCertAuth2026G2.p7c",
		"a CRL":                     "http://pki.acme.example.com/pkiops/crl/" + m + ".CRL",
		"a file not named for a CA": "http://pki.acme.example.com/certs/" + token + ".crt",
		"a token in a path":         "https://shop.acme.example.com/hooks/" + token,
		"a key id beside a locator": "http://pki.acme.example.com/certs/" + m + ".crt\nAKIA" + "QZ7RK2VXW9LMT4PY",
	}
	want := map[string]string{
		"an issuer's certificate":   "",
		"an issuer's chain":         "",
		"a CRL":                     "",
		"a file not named for a CA": urlPathWhy,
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
