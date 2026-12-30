// tests that a credential written under escapes is found even when the string also shows a shape of the same kind as it is, an example key or a description of a key's layout
// the collector judges each shape the unescaped string has that the string as it is doesnt, so a shown example never hides a real key, in data and in an annotation

package redactparity_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
)

// nebiusLayout is a CRD's description showing a key's layout with \n, as External Secrets' nebiusmysterybox provider does
const nebiusLayout = "Expected JSON structure:\n{\n  \"subject-credentials\": {\n    \"alg\": \"RS256\",\n    \"private-key\": \"-----BEGIN PRIVATE KEY-----\\n<private-key>\\n-----END PRIVATE KEY-----\\n\",\n    \"kid\": \"<public-key-id>\"\n  }\n}"

// check that a real key under \u escapes beside a shown example of its kind, or a shown layout of another kind, is replaced by the collector, so topology=single never sends it and the gatekeeper passes what split sends
func TestEscapedBesideShown(t *testing.T) {
	r := rand.New(rand.NewPCG(41, 43))
	now := time.Now()
	key, token := awsKey(r), ghToken(r)
	for name, c := range map[string]struct{ value, hidden string }{
		"an example key, then a key under \\u escapes":        {"aws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_access_key_id = " + unicodeEscaped(key), key},
		"a key under \\u escapes, then an example key":        {"aws_access_key_id = " + unicodeEscaped(key) + "\naws_access_key_id = AKIAIOSFODNN7EXAMPLE", key},
		"an example key broken by an escape after it":         {"aws_access_key_id = AKIAIOSFODNN7EXAMPLE\\u0041\naws_access_key_id = " + unicodeEscaped(key), key},
		"a shown key layout, then a token under \\u escapes":  {nebiusLayout + "\n" + unicodeEscaped(token), token},
		"a shown key layout, then a token with \\/ before it": {nebiusLayout + "\nhttps:\\/\\/acme.io\\/" + unicodeEscaped(token), token},
	} {
		for _, where := range []string{"data", "annotation"} {
			t.Run(name+"/"+where, func(t *testing.T) {
				meta := map[string]any{"name": "web", "namespace": "shop"}
				data := map[string]any{"color": "teal"}
				if where == "data" {
					data["blob"] = c.value
				} else {
					meta["annotations"] = map[string]any{"acme.io/notes": c.value}
				}
				obj := func() map[string]any {
					return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": data}
				}
				if v := direct(t, now, obj()); v == nil || !strings.HasPrefix(v.Rule, "credential:") {
					t.Errorf("the gatekeeper on the value as it is: got %v, want a credential", v)
				}
				s := memSnapshot(t, now, obj())
				// topology=single: what the collector sends holds the value neither as it is nor as JSON writes it
				if txt := snapshotText(s); strings.Contains(txt, c.value) || strings.Contains(txt, jsonText(c.value)) || strings.Contains(txt, jsonText(unicodeEscaped(c.hidden))) {
					t.Error("the collector kept it, topology=single would send it")
				}
				// topology=split: the gatekeeper passes what the collector sent
				if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
					t.Errorf("the gatekeeper locked down on what the collector sent: %v", v)
				}
			})
		}
	}
}

// jsonText gives back s as JSON writes it inside a string, without the quotes, and with <, > and & as they are, as the snapshot's manifests hold them
func jsonText(s string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.String()), `"`), `"`)
}

// check that a CRD's description showing shapes as they are and with escapes, but no shape the escapes alone make, is kept, the shapes it shows were judged where they are
func TestEscapedShownKept(t *testing.T) {
	now := time.Now()
	for name, value := range map[string]string{
		"a shown key layout":                    nebiusLayout,
		"a shown key layout, with \\/ in a URL": nebiusLayout + "\nsee https:\\/\\/docs.acme.io\\/keys",
		"a Helm printf with \\\" and \\n":       `{{ printf "key: \"%s\"\n" .Values.key }}`,
		"a Grafana URL with %2F and %20":        "https://grafana.acme.io/d/shop?var-ns=shop%2Fweb&from=now%20-1h",
		"an escaped CA bundle placeholder":      `-----BEGIN CERTIFICATE-----\nMIIB<ca-body>\n-----END CERTIFICATE-----\n`,
	} {
		t.Run(name, func(t *testing.T) {
			obj := map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "stores.shop.acme.io", "namespace": ""},
				"spec": map[string]any{"group": "shop.acme.io", "versions": []any{map[string]any{"name": "v1", "schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type": "object", "properties": map[string]any{"credsRef": map[string]any{"type": "object", "description": value}}}}}}}}
			before := direct(t, now, obj)
			s := memSnapshot(t, now, obj)
			// a value the gatekeeper passes as it is is kept as it is
			if before == nil && !strings.Contains(s.GetResources()[0].GetManifestJson(), jsonText(value)) {
				t.Errorf("the value wasnt kept: %v", s.GetResources()[0].GetRedactions())
			}
			if _, v := contract.Check(context.Background(), gapBody(t, s), now); v != nil {
				t.Errorf("the gatekeeper locked down on what the collector sent: %v", v)
			}
		})
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
