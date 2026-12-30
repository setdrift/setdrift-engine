package redact

import (
	"encoding/base64"
	"strings"
	"testing"
)

// check that Message drops every credential form an API server's or a webhook's error can quote, and the rest of its line or block
// made-up values only, each leak word must be gone and a placeholder in its place
func TestMessageForms(t *testing.T) {
	b64JSON := base64.StdEncoding.EncodeToString([]byte(`{"password":"made-up-b64"}`))
	for msg, leak := range map[string]string{
		// a value split across words, the rest of the line goes
		`webhook said password: made up value here`: "made up value here",
		`denied token = made-up-1 made-up-2`:        "made-up-1 made-up-2",
		// YAML block scalars, | and >-, the lines under the key go
		"webhook sent:\n  password: |\n    made-up-3\n    made-up-4\n  name: shop": "made-up-3 made-up-4",
		"webhook sent:\n  token: >-\n    made-up-5\n\n    made-up-6\nok":           "made-up-5 made-up-6",
		"webhook sent:\n  secret:\n    made-up-7":                                  "made-up-7",
		// URL-encoded forms
		`Post "https://audit.shop.svc/?password%3Dmade-up-8&x=1"`: "made-up-8",
		`header Authorization%3A%20Bearer%20made-up-9 refused`:    "made-up-9",
		`body %22token%22%3A%22made-up-10%22`:                     "made-up-10",
		// Go-escaped JSON
		`webhook said "{\"password\":\"made-up-11\",\"user\":\"shop\"}"`: "made-up-11",
		// the auth schemes
		`sent Negotiate YIIGmadeup12== and failed`:                     "YIIGmadeup12==",
		`sent Digest username="shop", response="made-up-13"`:           "made-up-13",
		`Authorization: Digest username="shop", response="made-up-14"`: "made-up-14",
		`sent Basic c2hvcDptYWRlLXVwLTE1 back`:                         "c2hvcDptYWRlLXVwLTE1",
		`sent Bearer made-up-16 back`:                                  "made-up-16",
		// flags and headers outside the key list
		`exec: tool --token -made-up-17 --verbose`:      "made-up-17",
		`exec: tool --pass made-up-18`:                  "made-up-18",
		`exec: tool --auth made-up-19`:                  "made-up-19",
		`exec: mysql -u shop -p made-up-20`:             "made-up-20",
		`config had client_secret made-up-21 in it`:     "made-up-21",
		`config had private_key made-up-22`:             "made-up-22",
		`header X-Auth made-up-23 refused`:              "made-up-23",
		`header X-Auth-Token: made-up-24 refused`:       "made-up-24",
		`header Cookie: session=made-up-25; theme=dark`: "made-up-25",
		`header Cookie made-up-26`:                      "made-up-26",
		// base64 of JSON
		"webhook echoed " + b64JSON + " back": b64JSON,
		// the forms shownText caught before
		`webhook said {"password": "made-up-27"} is invalid`: "made-up-27",
		`exec failed: tool --password made-up-28 --verbose`:  "made-up-28",
		`data.key=bWFkZS11cC12YWx1ZQ== in the request`:       "bWFkZS11cC12YWx1ZQ==",
	} {
		got := Message(msg)
		for _, l := range strings.Fields(leak) {
			if strings.Contains(got, l) {
				t.Errorf("Message(%q) = %q, has %q", msg, got, l)
			}
		}
		if !strings.Contains(got, Placeholder) {
			t.Errorf("Message(%q) = %q, no placeholder", msg, got)
		}
	}
	// checking the line after a block is kept, and what comes before a key
	if got := Message("webhook sent:\n  password: |\n    made-up-3\n  name: shop"); got != "webhook sent:\n  password: "+Placeholder+"\n  name: shop" {
		t.Errorf("block: %q", got)
	}
	// checking the text before the key is kept and the rest of the line goes, fail closed
	if got := Message(`conversion webhook failed: token=made-up-29 key "made-up-30", ok`); got != "conversion webhook failed: token="+Placeholder {
		t.Errorf("rest of line: %q", got)
	}
}

// check that words that only look like the keys are kept, so the cli's own wording and common API errors read as they were
func TestMessageKeepsPlainText(t *testing.T) {
	for _, msg := range []string{
		"Secrets weren't listed in 2 namespaces: shop, web",
		"may not list 2 types: secrets, configmaps",
		"kube-secret store ok",
		"tokens=3 and basic auth",
		`secrets is forbidden: User "system:serviceaccount:shop:viewer" cannot list resource "secrets" in API group "" at the cluster scope`,
		`Internal error occurred: failed calling webhook "audit.acme.io": Post "https://audit.shop.svc:443/?timeout=10s": context deadline exceeded`,
		"the image digest changed",
		Placeholder,
	} {
		if got := Message(msg); got != msg {
			t.Errorf("Message(%q) = %q, want it kept", msg, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
