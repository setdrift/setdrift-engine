// tests that the credentials vendors publish as examples, matched exactly, are kept by the collector and passed by the gatekeeper wherever they are, and that a credential beside one, or of the same shape, is still found

package redactparity_test

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
)

// the examples, AWS's two documented access key pairs, put together here so no line holds one whole
var vendorExamples = []string{"AKIA" + "IOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/" + "bPxRfiCYEXAMPLEKEY", "AKIA" + "I44QH8DHBEXAMPLE", "je7MtGbClwBF/2Zp9Utk/" + "h3yCo8nvbEXAMPLEKEY"}

// check that each example is kept in a CRD's description, a ConfigMap's data under a plain name, an annotation and a list, and passes the gatekeeper, so split never locks down on one
func TestVendorExamplesKept(t *testing.T) {
	now := time.Now()
	for _, e := range vendorExamples {
		for _, place := range []string{"description", "data", "annotation", "list"} {
			t.Run(e[:8]+"/"+place, func(t *testing.T) {
				v := "for example " + e + ", see the docs"
				obj := placed(place, v)
				if got := direct(t, now, obj); got != nil {
					t.Fatalf("the gatekeeper on the example as it is: %v", got)
				}
				s := memSnapshot(t, now, obj)
				if !strings.Contains(snapshotText(s), e) {
					t.Errorf("the collector didnt keep it: %v", s.GetResources()[0].GetRedactions())
				}
				if _, got := contract.Check(t.Context(), gapBody(t, s), now); got != nil {
					t.Errorf("the gatekeeper locked down on what the collector sent: %v", got)
				}
			})
		}
	}
}

// check that a credential beside an example, as the user or password of a URL around one, or of the example's shape but another key, is still found by both, so the exemption is the examples alone
func TestVendorExamplesHideNothing(t *testing.T) {
	r := rand.New(rand.NewPCG(71, 73))
	now := time.Now()
	example := vendorExamples[0]
	key := awsKey(r)
	pw := "Z7pq" + "R2xv9LmN4kTw"
	for name, c := range map[string]struct{ value, hidden string }{
		"a key beside the example":                    {"aws_access_key_id = " + example + "\naws_access_key_id = " + key, key},
		"a key glued after the example by a space":    {example + " " + key, key},
		"a URL whose user is the example":             {"https://" + example + ":" + pw + "@db.acme.io/shop", pw},
		"the example's shape, one letter changed":     {"aws_access_key_id = " + strings.Replace(example, "EXAMPLE", "EXAMPLF", 1), strings.Replace(example, "EXAMPLE", "EXAMPLF", 1)},
		"the example inside a longer key":             {"aws_access_key_id = " + key + example, key + example},
		"base64 of a line with the example and a key": {b64([]byte("id = " + example + "\nid = " + key + "\n")), b64([]byte("id = " + example + "\nid = " + key + "\n"))},
	} {
		for _, place := range []string{"data", "annotation", "list"} {
			t.Run(name+"/"+place, func(t *testing.T) {
				obj := placed(place, c.value)
				if got := direct(t, now, obj); got == nil {
					t.Fatal("the gatekeeper passed it as it is")
				}
				s := memSnapshot(t, now, obj)
				if strings.Contains(snapshotText(s), c.hidden) {
					t.Error("the collector kept it")
				}
				if _, got := contract.Check(t.Context(), gapBody(t, s), now); got != nil {
					t.Errorf("the gatekeeper locked down on what the collector sent: %v", got)
				}
			})
		}
	}
}

// placed gives back an object with v in a CRD's description, a ConfigMap's data under a plain name, an annotation, or a custom resource's list
func placed(place, v string) map[string]any {
	meta := map[string]any{"name": "web", "namespace": "shop"}
	switch place {
	case "description":
		return map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": "stores.shop.acme.io", "namespace": ""},
			"spec": map[string]any{"group": "shop.acme.io", "versions": []any{map[string]any{"name": "v1", "schema": map[string]any{"openAPIV3Schema": map[string]any{
				"type": "object", "properties": map[string]any{"credsRef": map[string]any{"type": "object", "description": v}}}}}}}}
	case "annotation":
		meta["annotations"] = map[string]any{"acme.io/notes": v}
		return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{"color": "teal"}}
	case "list":
		return map[string]any{"apiVersion": "shop.acme.io/v1", "kind": "Store", "metadata": meta, "spec": map[string]any{"notes": []any{"teal", v}}}
	}
	return map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": meta, "data": map[string]any{"notes": v}}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
