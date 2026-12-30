// tests that a credential in base64 written into JSON text by hand, wrapped with \n or with its slashes written \/, under \u escapes or percent-encoded, or compressed with bzip2, stops the gatekeeper,
// and that the collector replaces it first, in a ConfigMap's data and in an annotation, so the pair never sends it and never locks down
// xz isnt read, so a value under it stops the gatekeeper as encoded-too-deep and the collector replaces it as not checked, or drops the annotation

package redactparity_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
)

const (
	// bzipExample is bzip2 of a line naming an AWS access key ID that is no one's, printf 'aws_access_key_id = AKIA''SHOPDEMO7KEY2345\n' | bzip2 -9 | base64, Go has no bzip2 writer
	// AWS's documented example isnt a credential, so it cant stand in for one
	bzipExample = "QlpoOTFBWSZTWYKbdzEAAA5fgAAQQAAegiZqyCCuKAigIAAimkxpDCep6m1GNQoABoAAIJI4jIt2W7qRhbojPl78qCJ79kNQYoqIfi7kinChIQU27mI="
	// xzSettings is xz of 120 lines of settings with nothing secret in them, printf 'region us-east-1 owner team-shop\n' 120 times | xz -9 | base64
	xzSettings = "/Td6WFoAAATm1rRGBMBF+B4hARwAAAAAAAAAANgrfD7gD3cAPV0AORlJKkK6pR6Sabe16DZ175wmMWPbR4SGMMdfP1JrqBdIJ4rvjfbOyULsJDH8kywO9sn9Lex5QTy0Q9teAAAAAACSyd8MAQVCwQABYfgeAAAAEjN/yLHEZ/sCAAAAAARZWg=="
)

// jsonWrap gives back s wrapped at width with each line break written \n, as base64 | jq -Rs writes it
func jsonWrap(s string, width int) string {
	var lines []string
	for len(s) > width {
		lines = append(lines, s[:width])
		s = s[width:]
	}
	return strings.Join(append(lines, s), `\n`) + `\n`
}

// unicodeEscaped gives back s with every character written as a \u escape
func unicodeEscaped(s string) string {
	var b strings.Builder
	for _, r := range s {
		fmt.Fprintf(&b, `\u%04x`, r)
	}
	return b.String()
}

// check that each form stops the gatekeeper as it is, and that the collector replaces it, so the snapshot passes and holds none of it, in data and in an annotation
func TestEscapedAndCompressedForms(t *testing.T) {
	r := rand.New(rand.NewPCG(19, 23))
	now := time.Now()
	cred := []byte("aws_access_key_id = " + awsKey(r) + "\ntoken = " + ghToken(r) + "\n")
	bz, _ := base64.StdEncoding.DecodeString(bzipExample)
	xz, _ := base64.StdEncoding.DecodeString(xzSettings)
	allPercent := func(s string) string {
		var b strings.Builder
		for _, c := range []byte(s) {
			fmt.Fprintf(&b, "%%%02X", c)
		}
		return b.String()
	}
	for name, c := range map[string]struct{ value, rule string }{
		"base64 of gzip wrapped at 76 with \\n":  {jsonWrap(b64(gz(cred)), 76), "credential:"},
		"base64 wrapped at 64 with \\n":          {jsonWrap(b64([]byte(strings.Repeat("x", 30)+string(cred)+strings.Repeat("y", 30))), 64), "credential:"},
		"base64 of gzip with \\/":                {strings.ReplaceAll(b64(gz(cred)), "/", `\/`), "credential:"},
		"a token under \\u escapes":              {unicodeEscaped(ghToken(r)), "credential:"},
		"base64 of gzip percent-encoded":         {url.QueryEscape(b64(gz(cred))), "credential:"},
		"base64 of gzip percent-encoded in full": {allPercent(b64(gz(cred))), "credential:"},
		"base64 of bzip2":                        {b64(bz), "credential:"},
		"base64 of base64 of bzip2":              {b64([]byte(b64(bz))), "credential:"},
		"base64 of xz":                           {b64(xz), "encoded-too-deep"},
	} {
		for _, where := range []string{"data", "annotation"} {
			t.Run(name+"/"+where, func(t *testing.T) {
				meta := map[string]any{"name": "web", "namespace": "shop"}
				data := map[string]any{"color": "teal"}
				if where == "data" {
					data["blob"] = c.value
				} else {
					meta["annotations"] = map[string]any{"acme.io/state": c.value}
				}
				obj := func() map[string]any {
					return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data}
				}
				if v := direct(t, now, obj()); v == nil || !strings.HasPrefix(v.Rule, c.rule) {
					t.Errorf("the gatekeeper on the value as it is: got %v, want %s", v, c.rule)
				}
				s := memSnapshot(t, now, obj())
				j, _ := json.Marshal(c.value)
				if txt := snapshotText(s); strings.Contains(txt, c.value) || strings.Contains(txt, string(j[1:len(j)-1])) {
					t.Error("the collector kept it")
				}
				if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
					t.Errorf("the gatekeeper locked down on what the collector sent: %v", v)
				}
				// an annotation the collector cant read is dropped as a copy it couldnt rule out, a field is replaced as not checked
				if c.rule == "encoded-too-deep" && where == "data" && !codes(s)["VALUE_NOT_CHECKED"] {
					t.Errorf("want VALUE_NOT_CHECKED, got %v", codes(s))
				}
			})
		}
	}
}

// check that a Secret's copy in an annotation as base64 wrapped with \n, or with its slashes written \/, stops the gatekeeper as not-redacted, and that the collector drops it
func TestEscapedSecretCopy(t *testing.T) {
	now := time.Now()
	secret := b64([]byte(`{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"shop","labels":{"tier":"???"}},"data":{"mode":"ZGVidWc/Pz8+Pj4="},"type":"Opaque"}`))
	for name, value := range map[string]string{
		"wrapped with \\n": jsonWrap(secret, 76),
		"with \\/":         strings.ReplaceAll(secret, "/", `\/`),
	} {
		t.Run(name, func(t *testing.T) {
			if value == secret {
				t.Fatal("the form didnt change the base64")
			}
			obj := func() map[string]any {
				return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]any{"color": "teal"},
					"metadata": map[string]any{"name": "web", "namespace": "shop", "annotations": map[string]any{"acme.io/applied": value}}}
			}
			if v := direct(t, now, obj()); v == nil || v.Rule != "not-redacted" {
				t.Errorf("the gatekeeper on the copy as it is: got %v, want not-redacted", v)
			}
			s := memSnapshot(t, now, obj())
			if strings.Contains(snapshotText(s), "acme.io/applied") && strings.Contains(snapshotText(s), value[:40]) {
				t.Error("the collector kept it")
			}
			if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
				t.Errorf("the gatekeeper locked down on what the collector sent: %v", v)
			}
		})
	}
}

// check that a CRD's description showing a key's layout with \n, as External Secrets' nebiusmysterybox provider does, is kept, the shape it shows once unescaped is the one it showed already
func TestEscapedExampleKept(t *testing.T) {
	now := time.Now()
	desc := "Expected JSON structure:\n{\n  \"subject-credentials\": {\n    \"alg\": \"RS256\",\n    \"private-key\": \"-----BEGIN PRIVATE KEY-----\\n<private-key>\\n-----END PRIVATE KEY-----\\n\",\n    \"kid\": \"<public-key-id>\"\n  }\n}"
	crd := map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "stores.shop.acme.io", "namespace": ""},
		"spec": map[string]any{"group": "shop.acme.io", "versions": []any{map[string]any{"name": "v1", "schema": map[string]any{"openAPIV3Schema": map[string]any{
			"type": "object", "properties": map[string]any{"credsRef": map[string]any{"type": "object", "description": desc}}}}}}}}
	s := memSnapshot(t, now, crd)
	if !strings.Contains(s.GetResources()[0].GetManifestJson(), "subject-credentials") || len(s.GetResources()[0].GetRedactions()) > 0 {
		t.Errorf("the description wasnt kept: %v", s.GetResources()[0].GetRedactions())
	}
	if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
		t.Errorf("the gatekeeper: %v", v)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
