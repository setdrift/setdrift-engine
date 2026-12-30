// tests the round-9 review's probes, a secret under a neutral key after or beside a certificate, escaped, encoded or cut, and a UUID in error text in a place that names nothing

package redact

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// check that every round-9 shape of a config value is judged a secret and hidden whole
func TestRound9Payloads(t *testing.T) {
	tok := "Q7xT2vLm9Rk4Wc7Np3Hb6YdZq8xT2vLm"
	for name, v := range map[string]string{
		"open cert in a comment":   "# -----BEGIN CERTIFICATE-----\ngreeting = " + tok + "\n",
		"cert on the same line":    `{"ca": "-----BEGIN CERTIFICATE-----", "greeting": "` + tok + `"}`,
		"cert in one line of .env": "CA=-----BEGIN CERTIFICATE----- GREETING=" + tok,
		"JSON in a string":         `{"cfg": "{\"greeting\":\"` + tok + `\"}"}`,
		"literal line endings":     `name=shop\ngreeting=` + tok + `\nport=8080`,
		"backticks":                "name: shop\ngreeting: `" + tok + "`\n",
		"a bar":                    "name: shop\ngreeting: v|" + tok + "\n",
		"a trailing backslash":     "name=shop\ngreeting=" + tok + "\\\nport=1\n",
		"base64 of greeting = T":   base64.StdEncoding.EncodeToString([]byte("greeting = " + tok)),
		"CR-only .env":             "NAME=shop\rGREETING=" + tok + "\rPORT=8080\r",
		"one-line nginx":           "server { listen 80; set $greeting " + tok + "; }",
		"percent 5 times":          "password=" + strings.Repeat("%25", 4) + "3D" + "hunter2hunter2",
		"\\u escaped 3 times":      `a: \\\\u0070assword=hunter2hunter2`,
	} {
		if got, why := payloadSecrets(v); got != Placeholder && judge(v) == "" {
			t.Errorf("%s: kept, %q", name, why)
		}
	}
}

// check that error text keeps a UUID only in an ARM ID, an ARN or an id field, and hides one anywhere else
func TestRound9ErrorUUIDs(t *testing.T) {
	u := "0f8e2c4a-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	for _, in := range []string{"token (" + u + ")", "the token is " + u, "token--" + u, "secrets/prod/" + u, "reading\nsecretId: " + u, "secret\nrequestId: " + u, "boom " + u, "acme.com/" + u, "secrets/pvc-" + u, "token is pvc-" + u, "the token in subscription " + u, "secret\nsnapcontent-" + u} {
		if got := Scrub(fmt.Errorf("reading %s: %w", in, errors.New("boom"))); strings.Contains(got, u) {
			t.Errorf("kept %q: %q", in, got)
		}
	}
	for _, in := range []string{"/subscriptions/" + u + "/resourceGroups/MC_shop/providers/Microsoft.Compute/disks/pvc-" + u, "requestId: " + u, "Correlation ID: " + u, `"client_id":"` + u + `"`, "kubernetes.io/pvc-" + u, "arn:aws:acm:us-east-1:123456789012:certificate/" + u} {
		if got := Scrub(fmt.Errorf("reading %s: %w", in, errors.New("boom"))); !strings.Contains(got, in) {
			t.Errorf("lost %q: %q", in, got)
		}
	}
}

// check the break pass's shapes, entities, gzip, YAML in JSON in base64, a line continued, full-width letters, JSON never closed, a key labeled a certificate, XML and TOML, are judged a secret and hidden whole
func TestRound9BreakPass(t *testing.T) {
	tok := "Q7xT2vLm9Rk4Wc7Np3Hb6YdZq8xT2vLm"
	var gz bytes.Buffer
	w := gzip.NewWriter(&gz)
	if _, err := w.Write([]byte("NAME=shop\nGREETING=" + tok + "\n")); err != nil || w.Close() != nil {
		t.Fatal(err)
	}
	inner := base64.StdEncoding.EncodeToString([]byte(`{"cfg": "greeting: |\n  ` + tok + `\n"}`))
	full := strings.Map(func(r rune) rune {
		if r < 0x80 && r > ' ' {
			return r + 0xFEE0
		}
		return r
	}, tok)
	for name, v := range map[string]string{
		"html entities json":      `{&quot;greeting&quot;:&quot;` + tok + `&quot;}`,
		"gzip base64 env":         base64.StdEncoding.EncodeToString(gz.Bytes()),
		"yaml in json in base64":  "settings: " + inner,
		"properties continuation": "app.name=shop\napp.greeting=Q7xT2vLm9Rk4\\\n    Wc7Np3Hb6YdZq8xT2vLm\n",
		"fullwidth token":         "greeting = " + full + "\nport = 1\n",
		"unterminated json":       `{"name": "shop", "greeting": "` + tok + `"`,
		"key labeled a cert":      "-----BEGIN CERTIFICATE-----\nMC4CAQAwBQYDK2VwBCIEIDuFbuyhK9qXW3ZhF7vAPjVt2cRkYzx4b1oJgjk2mNhq\n-----END CERTIFICATE-----\n",
		"xml":                     "<config><greeting>" + tok + "</greeting></config>",
		"toml table array":        "[[servers]]\nname = \"a\"\ngreeting = '''" + tok + "'''\n",
	} {
		if got, _ := payloadSecrets(v); got != Placeholder && judge(v) == "" {
			t.Errorf("%s: kept", name)
		}
	}
}

// check that what the chart gate found public is kept, an SSH host key that parses as one and a list that isnt JSON, and a random token labeled an SSH key isnt
func TestRound9PublicKept(t *testing.T) {
	known := "github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n[ssh.github.com]:443 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl\n"
	for name, v := range map[string]string{"known hosts": known, "kyverno filters": "[*/*,kyverno,*][Event,*,*][*/*,kube-system,*][*/*,kube-public,*]",
		"feature list":      "features: [Checkout2, Payments3, Shipping4, Invoices5]\n",
		"feature yaml list": "features:\n  - Checkout2\n  - Payments3\n  - Shipping4\n  - Invoices5\n",
		"feature json list": `{"features": ["Checkout2", "Payments3", "Shipping4", "Invoices5"]}`,
		"feature env":       "FEATURES=CheckoutV2,PaymentsV3,ShippingV4,InvoicesV5\n",
		"jsonc comments":    "{\n  // the shop's settings\n  \"name\": \"shop\", /* port below */\n  \"port\": 8080\n}\n"} {
		if why := judge(v); why != "" {
			t.Errorf("%s: judged %q", name, why)
		}
	}
	if judge("gitlab.com ssh-rsa x\ngithub.com ssh-ed25519 Q7xT2vLm9Rk4Wc7Np3Hb6YdZq8xT2vLm\n") == "" {
		t.Error("a random token labeled an SSH key was kept")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
