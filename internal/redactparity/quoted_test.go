// tests that the collector and the gatekeeper agree on a URL whose userinfo holds a quote, both find it, and the gatekeeper finds nothing in what the collector gives back

package redactparity_test

import (
	"testing"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// check that both find each URL, and that once the collector redacts it neither finds anything and a second redaction changes nothing, each password split at its @ so secret scanners dont flag this file
func TestQuotedURLParity(t *testing.T) {
	for _, in := range []string{
		"psql 'postgres://app:Z7mK2'\"'\"'vL9" + "@db.acme.io/shop'",
		"psql 'postgres://app:Z7mK2'\\''vL9" + "@db.acme.io/shop'",
		"psql \"postgres://app:Z7mK2\\\"vL9" + "@db.acme.io/shop\"",
		"url: postgres://app:Z7mK2\"vL9" + "@db.acme.io/shop",
		"url: postgres://app:Z7mK2`vL9" + "@db.acme.io/shop",
		"url: postgres://app:'Z7mK2vL9'" + "@db.acme.io/shop",
		"url: postgres://app:Z7mK2',vL9" + "@db.acme.io/shop",
		"url: postgres://app:'@Z7mK2vL9" + "@db.acme.io/shop",
		"url: postgres://o,'brien:Z7mK2vL9" + "@db.acme.io",
		"url: https://Z7mK2AbCdEfGhIjKlMnOpQrStUv'vL9XyZ012345" + "@dev.azure.com/acme",
		"url: postgres%3A%2F%2Fapp%3AZ7mK2%27%2CvL9" + "%40db.acme.io",
		"url: https%3A%2F%2Fapp.acme.io%3A'Z7mK2vL9'" + "%40cache",
		"postgres%253A%252F%252Fapp%253AZ7mK2%2522vL9" + "%2540db.acme.io",
		`['redis:\u002f\u002fcache:6379','postgres:\u002f\u002fapp:Z7mK2"vL9` + `@db.acme.io']`,
		"redis://u','v" + "@acme.io&postgres://app:Z7mK2\"vL9" + "@db.acme.io",
		"a://deploy" + "@b://ghp_" + "Z7mK2AbCdEfGhIjKlMnOpQrStUvWxYz0123" + "@github.com",
		"git://deploy" + "@s3://Z7mK2AbCdEfGhIjKlMnOpQrStUvvL9XyZ012345" + "@bucket",
	} {
		if redact.CredentialKind(in) == "" || contract.Detect(in) == "" {
			t.Errorf("%q: collector %q, gatekeeper %q, want both to find it", in, redact.CredentialKind(in), contract.Detect(in))
			continue
		}
		out, _ := redact.Values(map[string]any{"v": "name: shop\n" + in + "\nport: 5432"})
		v := out.(map[string]any)["v"].(string)
		if redact.CredentialKind(v) != "" || contract.Detect(v) != "" {
			t.Errorf("%q: redacted to %q, collector %q, gatekeeper %q, want neither to find anything", in, v, redact.CredentialKind(v), contract.Detect(v))
		}
		again, _ := redact.Values(map[string]any{"v": v})
		if w := again.(map[string]any)["v"].(string); w != v {
			t.Errorf("%q: a second redaction gave %q, the first %q", in, w, v)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
