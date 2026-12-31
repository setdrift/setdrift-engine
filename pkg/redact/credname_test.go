// tests the names the role syncer judges a CRD's fields by, and that it takes every name redaction takes

package redact

import (
	"strings"
	"testing"
)

// check the names the role syncer judges a CRD's fields by: each credential word in any case and separator, plurals, and the names that are about one instead
func TestCredentialName(t *testing.T) {
	for _, n := range []string{"password", "PASSWORD", "db-passwd", "clientSecret", "client_secret", "apiKey", "api_key", "API-KEY", "privateKey", "private_key",
		"token", "tokens", "apiKeys", "credential", "credentials", "certKey", "certificate_key", "tlsKey", "sas", "connectionString", "connection_string", "passphrase",
		"kubeconfig", "kubeConfig", "KUBE_CONFIG", "bearer", "bearerToken", "authorization", "AUTHORIZATION", "pat", "githubPat", "GITHUB_PAT", "patValue",
		"jwk", "signingJwk", "otp", "otpCode", "seed", "walletSeed", "OTP_SEED",
		"passWord", "pass_word", "adminPassWord", "pw", "PW", "adminPw", "pem", "tlsPem", "keyData", "key_data", "keydata", "databaseUrl", "DATABASE_URL", "databaseurl",
		"webhookUrl", "slack_webhook_url", "webhookurl", "connectionstring"} {
		if !CredentialName(n) {
			t.Errorf("%s isn't a credential's name", n)
		}
	}
	for _, n := range []string{"passwordSecretRef", "secretName", "tokenTTL", "keys", "key", "name", "status", "certificateRef", "connectionStringName", "address", "bypass",
		"path", "paths", "pattern", "patterns", "patch", "spatial", "kubeconfigPath", "authorizationMode", "bearerTokenFile", "jwksUri", "otpEnabled",
		"seedNodes", "seedProvider", "kube", "config", "pemFile", "pwFile", "keyDataSecretRef", "webhookUrlSecretRef", "databaseUrlRef", "url", "webhook", "database",
		"word", "keyName", "dataKey", "existingToken", "caPem", "root-cert.pem", "CA_PEM", "certPem", "chain.pem", "PEM_ENCODING", "passwordEncoding"} {
		if CredentialName(n) {
			t.Errorf("%s is taken for a credential's name", n)
		}
	}
}

// check that CredentialName takes every name redaction's secretName takes, by construction from redaction's own word tables,
// each word alone, after a neutral word and before a word that rules it out, in each case and separator, so the role syncer is never looser than redaction
func TestCredentialNameCoversRedaction(t *testing.T) {
	var words []string
	for w := range secretSegments {
		words = append(words, w)
	}
	for w := range lastSegments {
		words = append(words, w)
	}
	for _, w := range secretSuffixes {
		words = append(words, "db"+w)
	}
	for q := range keyQualifiers {
		words = append(words, q+" key", q+"key")
	}
	notValue := make([]string, 0, len(notValueSegments))
	for w := range notValueSegments {
		notValue = append(notValue, w)
	}
	cases := 0
	for _, w := range words {
		for _, shape := range [][]string{{w}, {"shop", w}, {w, "value"}, {"shop", w, "2"}} {
			for _, extra := range append([]string{""}, notValue...) {
				parts := strings.Fields(strings.Join(shape, " ") + " " + extra)
				for _, name := range []string{strings.Join(parts, "_"), strings.ToUpper(strings.Join(parts, "-")), camel(parts)} {
					cases++
					if secretName(name) && !CredentialName(name) {
						t.Errorf("redaction takes %q for a secret's name and the role syncer doesn't", name)
					}
				}
			}
		}
	}
	if cases < 10000 {
		t.Fatalf("only %d names were built", cases)
	}
}

// camel joins words as camelCase, like dbPassword
func camel(parts []string) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 && p != "" {
			p = strings.ToUpper(p[:1]) + p[1:]
		}
		b.WriteString(p)
	}
	return b.String()
}

// check the names the role syncer takes for pointing to a credential kept elsewhere, by their last word or existing then secret, and the ones that could hold it
func TestCredentialPointer(t *testing.T) {
	for _, n := range []string{"secretRef", "passwordSecretRef", "secretName", "keyFile", "tokenPath", "name", "secretNames", "existingSecret", "existing_secret",
		"existingSecretPasswordKey", "EXISTING_SECRETS", "credentialsSelector"} {
		if !CredentialPointer(n) {
			t.Errorf("%s isn't taken for a pointer", n)
		}
	}
	for _, n := range []string{"existingToken", "existingPassword", "existing", "secret", "key", "value", "token", "existingKey", "secretKey", ""} {
		if CredentialPointer(n) {
			t.Errorf("%s is taken for a pointer", n)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
