// tests the gatekeeper's detector: each strong format hits, ordinary configuration and the collector's marker dont
// every credential shape is put together from parts here, so no file holds one whole

package contract

import (
	"encoding/base64"
	"strings"
	"testing"
)

// check each format, as it is and inside one layer of base64
func TestDetectFormats(t *testing.T) {
	x := func(n int) string { return strings.Repeat("x", n) }
	cases := map[string]string{
		"private-key":       "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIE",
		"aws-key":           fakeKey,
		"github-token":      "ghp" + "_" + strings.Repeat("a1B2", 9),
		"slack-token":       "xox" + "b-" + strings.Repeat("1234567890-", 3) + "abcdef",
		"stripe-key":        "sk" + "_live_" + strings.Repeat("a1B2", 6),
		"google-key":        "AI" + "za" + strings.Repeat("a1B2_", 7),
		"jwt":               "eyJ" + x(12) + ".eyJ" + x(20) + "." + x(24),
		"azure-storage-key": "DefaultEndpointsProtocol=https;AccountName=acme;Account" + "Key=" + strings.Repeat("a1B2", 21) + "ab==",
		"url-password":      "postgres://shop:" + "hunter2hunter2" + "@db.shop.svc:5432/shop",
	}
	for rule, s := range cases {
		if got := detect("prefix " + s + " suffix"); got != rule {
			t.Errorf("%s: got %q", rule, got)
		}
		enc := base64.StdEncoding.EncodeToString([]byte("some padding here " + s + " and some more padding"))
		if got := detect(enc); got != rule {
			t.Errorf("%s in base64: got %q", rule, got)
		}
	}
}

// check that what a healthy snapshot holds never hits: the marker in each form, references, and ordinary values
func TestDetectClean(t *testing.T) {
	for _, s := range []string{
		"SETDRIFT_REDACTED",
		`{"auths":{"SETDRIFT_REDACTED":{"auth":"U0VURFJJRlRfUkVEQUNURUQ="}}}`,
		"postgres://shop:SETDRIFT_REDACTED@db.svc:5432/shop",
		"postgres://shop:$(DB_PASSWORD)@db.shop.svc:5432/shop",
		"postgres://shop:${DB_PASSWORD}@db.shop.svc:5432/shop",
		"redis://:{{ .Values.redis.password }}@redis:6379",
		"https://registry.example.com:5000/acme/web@sha256:" + strings.Repeat("0a", 32),
		"http://web.shop.svc:8080/healthz",
		"arn:aws:iam::123456789012:role/acme-shop",
		"registry.example.com/acme/web:1.4.2",
		"sha256:" + strings.Repeat("ab", 32),
		strings.Repeat("QUJDREVGR0hJSktMTU5PUFFSU1RVVldYWVo=", 4),
		"-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----",
		"-----BEGIN PUBLIC KEY-----",
		"AKIAshort", "MAKIAIOSFODNN7EXAMPLEX",
		"ssh://git@github.com:acme/shop.git",
		"s3://acme-snapshots/clusters/shop",
	} {
		if got := detect(s); got != "" {
			t.Errorf("%q hit %s", s, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
