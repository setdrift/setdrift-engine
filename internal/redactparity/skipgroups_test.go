// tests that the collector and the gatekeeper agree on the objects the collector leaves alone but for credentials, a CRD's schema, a SealedSecret and a SecretProviderClass
// a credential the gatekeeper refuses there is replaced by the collector, so split never locks down on it, and a setting a description only shows is kept, as the gatekeeper passes it

package redactparity_test

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
)

// randomOf gives back n characters from alphabet, random and made at run time, so no line here holds a credential
func randomOf(r *rand.Rand, alphabet string, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[r.IntN(len(alphabet))]
	}
	return string(b)
}

// check that each credential shape the gatekeeper refuses as it is, in a CRD's description, a property's name, a SealedSecret's template and a SecretProviderClass's parameters, is replaced by the collector,
// and that what the gatekeeper passes there, the vendors' example keys and settings a description shows, is kept as it is
func TestSkipGroupsParity(t *testing.T) {
	r := rand.New(rand.NewPCG(83, 89))
	const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b64set := alnum + "+/"
	refused := map[string]string{
		"an AWS key":                     awsKey(r),
		"an AWS key glued to an example": awsKey(r) + vendorExamples[0],
		"a GitHub token":                 ghToken(r),
		"a Slack token":                  "xoxb-" + randomOf(r, alnum, 24),
		"a Stripe key":                   "sk_" + "live_" + randomOf(r, alnum, 24),
		"a Google API key":               "AIza" + randomOf(r, alnum, 35),
		"a JSON web token":               "eyJ" + randomOf(r, alnum, 12) + ".eyJ" + randomOf(r, alnum, 12) + "." + randomOf(r, alnum, 20),
		"a SetDrift API token":           "sdt_" + randomOf(r, alnum, 43),
		"an Azure storage account key":   "AccountKey=" + randomOf(r, b64set, 86) + "==",
		"a URL with a password":          "postgres://shop:" + randomOf(r, alnum, 14) + "@db.acme.io/shop",
		"a URL with a token as its user": "https://" + randomOf(r, alnum, 52) + "@dev.azure.com/acme/shop/_git/shop",
		"a private key":                  "-----BEGIN " + "PRIVATE KEY-----\n" + randomOf(r, b64set, 64) + "\n-----END PRIVATE KEY-----",
	}
	kept := map[string]string{
		"an example key":                 "for example " + vendorExamples[0],
		"an example pair":                "aws_access_key_id = " + vendorExamples[2] + "\naws_secret_access_key = " + vendorExamples[3],
		"a password a description shows": "password: changeme123",
		"a connection string's layout":   "Server=db;Database=shop;User Id=shop;Password=<password>;",
		"a private key's layout":         "-----BEGIN PRIVATE KEY-----\n<private-key>\n-----END PRIVATE KEY-----",
	}
	// places gives back the objects with v in each place the collector leaves alone but for credentials
	places := func(v string) map[string]map[string]any {
		crdKey := placed("description", "the store's credentials")
		props := crdKey["spec"].(map[string]any)["versions"].([]any)[0].(map[string]any)["schema"].(map[string]any)["openAPIV3Schema"].(map[string]any)["properties"].(map[string]any)
		props[v] = map[string]any{"type": "string"}
		return map[string]map[string]any{
			"a CRD's description": placed("description", "use "+v+" here"),
			"a property's name":   crdKey,
			"a SealedSecret's template": {"apiVersion": "bitnami.com/v1alpha1", "kind": "SealedSecret", "metadata": map[string]any{"name": "web", "namespace": "shop"},
				"spec": map[string]any{"template": map[string]any{"metadata": map[string]any{"annotations": map[string]any{"acme.io/notes": v}}}}},
			"a SecretProviderClass's parameters": {"apiVersion": "secrets-store.csi.x-k8s.io/v1", "kind": "SecretProviderClass", "metadata": map[string]any{"name": "web", "namespace": "shop"},
				"spec": map[string]any{"provider": "aws", "parameters": map[string]any{"objects": v}}},
		}
	}
	now := time.Now()
	for _, c := range []struct {
		values  map[string]string
		refused bool
	}{{refused, true}, {kept, false}} {
		for name, v := range c.values {
			for place, obj := range places(v) {
				t.Run(name+"/"+place, func(t *testing.T) {
					// a property's name is a key, an example or a layout as a key isnt a case
					if place == "a property's name" && (!c.refused || strings.ContainsAny(v, "\n")) {
						t.Skip("only a single-line credential is a key")
					}
					if got := direct(t, now, obj); (got != nil) != c.refused {
						t.Fatalf("the gatekeeper on it as it is: %v, want refused %v", got, c.refused)
					}
					s := memSnapshot(t, now, obj)
					// the manifests are JSON, so v is looked for as JSON writes it, invoking jsonText, its defined in shown_test.go
					text, shown := snapshotText(s), jsonText(v)
					if c.refused && strings.Contains(text, shown) {
						t.Error("the collector kept it")
					}
					if !c.refused && (!strings.Contains(text, shown) || len(s.GetResources()[0].GetRedactions()) > 0) {
						t.Errorf("the collector replaced what the gatekeeper passes: %v", s.GetResources()[0].GetRedactions())
					}
					if _, got := contract.Check(t.Context(), gapBody(t, s), now); got != nil {
						t.Errorf("the gatekeeper locked down on what the collector sent: %v", got)
					}
				})
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
