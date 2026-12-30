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
		"private-key":        "-----BEGIN RSA " + "PRIVATE KEY-----\nMIIE" + strings.Repeat("pAIBAAKCAQEA", 4),
		"aws-key":            fakeKey,
		"github-token":       "ghp" + "_" + strings.Repeat("a1B2", 9),
		"slack-token":        "xox" + "b-" + strings.Repeat("1234567890-", 3) + "abcdef",
		"stripe-key":         "sk" + "_live_" + strings.Repeat("a1B2", 6),
		"google-key":         "AI" + "za" + strings.Repeat("a1B2_", 7),
		"jwt":                "eyJ" + x(12) + ".eyJ" + x(20) + "." + x(24),
		"azure-storage-key":  "DefaultEndpointsProtocol=https;AccountName=acme;Account" + "Key=" + strings.Repeat("a1B2", 21) + "ab==",
		"setdrift-api-token": "sdt" + "_" + strings.Repeat("A", 43),
		"url-password":       "postgres://shop:" + "hunter2hunter2" + "@db.shop.svc:5432/shop",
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

// check the private key forms a config holds: on its own lines, in JSON with escaped newlines, on one line, and encrypted with PEM headers
func TestDetectPrivateKeyForms(t *testing.T) {
	head, body := "-----BEGIN RSA "+"PRIVATE KEY-----", strings.Repeat("MIIEpAIBAAKCAQEA", 3)
	for _, s := range []string{
		head + "\n" + body + "\n",
		`{"key": "` + head + `\n` + body + `\n-----END RSA PRIVATE KEY-----"}`,
		head + " " + body,
		head + "\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0A1B2C3D4E5F\n\n" + body,
		`"` + head + `\nProc-Type: 4,ENCRYPTED\nDEK-Info: AES-128-CBC,0A1B2C3D4E5F\n\n` + body + `"`,
	} {
		if got := detect(s); got != "private-key" {
			t.Errorf("%q: got %q", s, got)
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
		// a placeholder in a CRD's schema description, external-secrets' nebiusmysterybox provider (seen on the fixture, 2026-12-23)
		`"private-key": "-----BEGIN ` + `PRIVATE KEY-----\n<private-key>\n-----END PRIVATE KEY-----\n",`,
		"-----BEGIN OPENSSH " + "PRIVATE KEY-----\n...\n-----END OPENSSH PRIVATE KEY-----",
		"-----BEGIN " + "PRIVATE KEY-----",
		"AKIAshort", "MAKIAIOSFODNN7EXAMPLEX",
		"ssh://git@github.com:acme/shop.git",
		"s3://acme-snapshots/clusters/shop",
		"sdt" + "_" + strings.Repeat("A", 42), "sdt" + "_" + strings.Repeat("A", 44), "xsdt" + "_" + strings.Repeat("A", 43),
	} {
		if got := detect(s); got != "" {
			t.Errorf("%q hit %s", s, got)
		}
	}
}

// check that the vendors' example credentials are no shape, matched exactly, and that a URL around one or a key of their shape still is
func TestExamplesNotCredentials(t *testing.T) {
	for _, e := range examples {
		for _, s := range []string{e, "aws_access_key_id = " + e, `"` + e + `"`, "see " + e + "\nand " + e} {
			if got := detect(s); got != "" {
				t.Errorf("%q: got %s", s, got)
			}
		}
	}
	for _, s := range []string{
		"aws_access_key_id = " + strings.Replace(examples[0], "EXAMPLE", "EXAMPLF", 1),
		examples[0] + " " + fakeKey,
		"https://" + examples[0] + ":Z7pq" + "R2xv9LmN4kTw" + "@db.acme.io/shop",
	} {
		if detect(s) == "" {
			t.Errorf("%q: found nothing", s)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
