// tests that a credential the gatekeeper finds in metadata or status the collector redacts first, so a snapshot holding one isnt written for the gatekeeper to stop

package redactparity_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// gatekeeperHit takes decoded JSON and gives back the path and rule of the first string the gatekeeper flags, empty when theres none
// only values, a key the gatekeeper flags is a gap the collector has everywhere, not one of metadata and status
func gatekeeperHit(v any, path string) string {
	// checking what kind of value it is, maps and lists are gone through, strings detected
	switch n := v.(type) {
	case map[string]any:
		for k, c := range n {
			if r := gatekeeperHit(c, path+"."+k); r != "" {
				return r
			}
		}
	case []any:
		for i, c := range n {
			if r := gatekeeperHit(c, fmt.Sprintf("%s[%d]", path, i)); r != "" {
				return r
			}
		}
	case string:
		// invoking Detect, its defined in internal/gatekeeper/contract
		if r := contract.Detect(n); r != "" {
			return path + ": " + r
		}
	}
	return ""
}

// check that for a key in base64, a private key in base64 and a key run into a word, in a label, an annotation, status or spec, the gatekeeper finds it and the collector redacts it so the gatekeeper finds nothing after
func TestMetadataStatusParity(t *testing.T) {
	values := map[string]string{
		"base64 AWS key":     base64.StdEncoding.EncodeToString([]byte("aws_access_key_id = AKIAIOSFODNN7EXAMPLE\n")),
		"base64 PEM":         base64.StdEncoding.EncodeToString([]byte("-----BEGIN RSA PRIVATE " + "KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\n-----END RSA PRIVATE KEY-----\n")),
		"AWS key and a word": "AKIAIOSFODNN7EXAMPLE_backup",
	}
	for name, v := range values {
		for _, where := range []string{"label", "annotation", "status", "spec"} {
			t.Run(name+" in "+where, func(t *testing.T) {
				obj := map[string]any{"apiVersion": "acme.io/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop", "namespace": "acme"}}
				md := obj["metadata"].(map[string]any)
				// putting the value where the case says
				switch where {
				case "label":
					md["labels"] = map[string]any{"k": v}
				case "annotation":
					md["annotations"] = map[string]any{"k": v}
				case "status":
					obj["status"] = map[string]any{"k": v}
				case "spec":
					obj["spec"] = map[string]any{"k": v}
				}
				// checking if the gatekeeper finds it before, so the case is one it judges
				if gatekeeperHit(obj, "") == "" {
					t.Fatal("the gatekeeper finds nothing before redaction")
				}
				o := resource.New(&unstructured.Unstructured{Object: obj})
				// invoking Process to run the collector's redactor, its defined in pkg/redact/redact.go
				if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
					t.Fatal(err)
				}
				b, err := json.Marshal(o.Object)
				if err != nil {
					t.Fatal(err)
				}
				var back any
				if err := json.Unmarshal(b, &back); err != nil {
					t.Fatal(err)
				}
				// checking if the collector redacted it and the gatekeeper finds nothing left
				if len(o.Redactions) == 0 {
					t.Error("the collector redacted nothing")
				}
				if r := gatekeeperHit(back, ""); r != "" {
					t.Errorf("the gatekeeper still finds %s", r)
				}
			})
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
