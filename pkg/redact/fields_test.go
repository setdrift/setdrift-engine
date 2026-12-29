// tests the fields an API defines to hold a secret in plain text are redacted whatever their value looks like, and only those

package redact_test

import (
	"encoding/json"
	"strings"
	"testing"
)

// check that a BackendConfig's IAP client secret and every Cloud CDN signing key are redacted, each once, and its other fields kept
func TestBackendConfigSecretFields(t *testing.T) {
	// fake values made here, short and plain, so only the field's path can tell they're secrets
	secret, key := strings.Repeat("gh", 3), strings.Repeat("ij", 3)
	for _, version := range []string{"cloud.google.com/v1", "cloud.google.com/v1beta1"} {
		o := process(t, `{"apiVersion":"`+version+`","kind":"BackendConfig","metadata":{"name":"web","namespace":"shop"},"spec":{`+
			`"iap":{"enabled":true,"oauthclientCredentials":{"secretName":"iap-oauth","clientID":"acme-client","clientSecret":"`+secret+`"}},`+
			`"cdn":{"enabled":true,"signedUrlKeys":[{"keyName":"k0","keyValue":"`+key+`"},{"keyName":"k1","keyValue":""},{"keyName":"k2","keyValue":"`+key+`"}]}}}`)
		want := []string{"spec.cdn.signedUrlKeys[0].keyValue", "spec.cdn.signedUrlKeys[2].keyValue", "spec.iap.oauthclientCredentials.clientSecret"}
		if got := paths(o); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s redacted:\n%s\nwant:\n%s", version, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		b, _ := json.Marshal(o.Object)
		if strings.Contains(string(b), secret) || strings.Contains(string(b), key) {
			t.Errorf("%s: a secret survived: %s", version, b)
		}
		for _, kept := range []string{"iap-oauth", "acme-client", `"keyName":"k2"`} {
			if !strings.Contains(string(b), kept) {
				t.Errorf("%s: %s was redacted", version, kept)
			}
		}
	}
}

// check that the same fields of another kind are judged as any value is, so a short plain one stays
func TestSecretFieldsOnlyTheirKind(t *testing.T) {
	plain := strings.Repeat("kl", 3)
	o := process(t, `{"apiVersion":"shop.acme.example.com/v1","kind":"Cart","metadata":{"name":"web","namespace":"shop"},"spec":{"cdn":{"signedUrlKeys":[{"keyValue":"`+plain+`"}]}}}`)
	if got := paths(o); len(got) != 0 {
		t.Errorf("redacted %v from a Cart", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
