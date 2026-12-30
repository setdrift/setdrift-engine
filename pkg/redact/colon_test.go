// tests that a password ending in a colon is judged a credential, and that a name whose value is the next line's key, like secret: then name:, isnt

package redact

import "testing"

// check that a password ending in a colon on its own line is judged a credential, the passwords are fake
func TestColonEndedPassword(t *testing.T) {
	for _, in := range []string{
		"password: Zq8xW2vLr5Tn9Kp3:",
		"a = 1\ndb password: Zq8xW2vLr5Tn9Kp3:\nb = 2",
		"--password=Zq8xW2vLr5Tn9Kp3:",
		"db_password = 'Zq8xW2vLr5Tn9Kp3:'",
	} {
		if CredentialKind(in) == "" {
			t.Errorf("CredentialKind(%q) found nothing", in)
		}
	}
}

// check that a name whose value is the next line's key, opening a block, isnt judged a credential
func TestColonNextLineKey(t *testing.T) {
	for _, in := range []string{
		"enableToken: false\nshopToken:\n  audience: shop",
		"dbPassword:\n  shopVault:\n    path: shop/db",
		"secret:\r\n  name: shop-db",
	} {
		if got := CredentialKind(in); got != "" {
			t.Errorf("CredentialKind(%q) = %q, want nothing", in, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
