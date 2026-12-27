// tests that a credential the gatekeeper finds in metadata or status the collector redacts first, so a snapshot holding one isnt written for the gatekeeper to stop

package redactparity_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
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

// boundaryObj takes where a value goes and the value and gives back an object holding it there, as in TestBoundaryParity
func boundaryObj(where, v string) map[string]any {
	obj := map[string]any{"apiVersion": "acme.io/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop", "namespace": "acme"}}
	md := obj["metadata"].(map[string]any)
	// putting the value where the case says
	switch where {
	case "label":
		md["labels"] = map[string]any{"k": v}
	case "name":
		md["name"] = v
	case "owner":
		md["ownerReferences"] = []any{map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": v, "uid": "u"}}
	case "spec":
		obj["spec"] = map[string]any{"k": v}
	case "status":
		obj["status"] = map[string]any{"a": map[string]any{"b": v}}
	}
	return obj
}

// check that a GitHub token with a word after it, or a Slack token or a Stripe key with an underscore before it, the gatekeeper finds, the collector redacts, or keeps out when it names the object, so the gatekeeper finds nothing after
// the gatekeeper takes an underscore as a separator there, so the collector has its bounds, each token is run into the characters around it in a label, a name, an owner, spec and status
func TestBoundaryParity(t *testing.T) {
	github := "gh" + "p_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789"
	slack := "xo" + "xb-123456789012-abcdefghijklmnop"
	stripe := "sk" + "_live_abcdefghijklmnopqrstuvwx"
	around := []string{"", " ", "-", ".", "/", ":", "=", "\"", "\n", "a=", "key: ", "x", "Z", "1", "_", "%20", "\\n"}
	var values []string
	for _, a := range around {
		values = append(values, a+github+"_", "_"+slack+a, "_"+stripe+a)
	}
	// Stripe keys of 20 to 23 characters, the shortest the gatekeeper finds, alone and run into a word
	for n := 20; n <= 23; n++ {
		short := "sk" + "_live_" + "abcdefghijklmnopqrstuvwx"[:n]
		values = append(values, short, "_"+short, "key: "+short+" ")
	}
	judged := 0
	for _, v := range values {
		for _, where := range []string{"label", "name", "owner", "spec", "status"} {
			obj := boundaryObj(where, v)
			// checking if the gatekeeper finds it before, if not the case isnt one it judges
			if gatekeeperHit(obj, "") == "" {
				continue
			}
			judged++
			o := resource.New(&unstructured.Unstructured{Object: obj})
			// invoking Process to run the collector's redactor, its defined in pkg/redact/redact.go
			out, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o})
			if err != nil {
				t.Fatal(err)
			}
			// checking if the object was kept out, as one whose name holds a credential is
			if len(out) == 0 {
				if where != "name" {
					t.Errorf("%s in %s: the object was kept out", strconv.Quote(v), where)
				}
				continue
			}
			b, err := json.Marshal(out[0].Object)
			if err != nil {
				t.Fatal(err)
			}
			var back any
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			if r := gatekeeperHit(back, ""); r != "" {
				t.Errorf("%s in %s: the gatekeeper still finds %s", strconv.Quote(v), where, r)
			}
		}
	}
	// checking if the gatekeeper judged the cases, so the test isnt passing on none
	if judged < 200 {
		t.Errorf("the gatekeeper judged only %d cases", judged)
	}
}

// check that a tracking id with a token as its app, namespace or name, that the gatekeeper finds, the collector redacts so the gatekeeper finds nothing after, and that one without a token is kept as it is
func TestTrackingIDParity(t *testing.T) {
	slack := "xo" + "xb-123456789012-abcdefghijklmnop"
	for _, id := range []string{
		slack + ":apps/Deployment:shop/web",
		"shop:apps/Deployment:" + slack + "/web",
		"shop:apps/Deployment:shop/" + slack,
		"shop:apps/Deployment:shop/web",
	} {
		for _, api := range []bool{true, false} {
			obj := map[string]any{"kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "shop",
				"annotations": map[string]any{"argocd.argoproj.io/tracking-id": id}}}
			if api {
				obj["apiVersion"] = "apps/v1"
			}
			found := gatekeeperHit(obj, "") != ""
			o := resource.New(&unstructured.Unstructured{Object: obj})
			// invoking Process to run the collector's redactor, its defined in pkg/redact/redact.go
			out, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o})
			if err != nil {
				t.Fatal(err)
			}
			if len(out) != 1 {
				t.Fatalf("%s: kept %d objects, want 1", id, len(out))
			}
			b, err := json.Marshal(out[0].Object)
			if err != nil {
				t.Fatal(err)
			}
			var back any
			if err := json.Unmarshal(b, &back); err != nil {
				t.Fatal(err)
			}
			// checking if the gatekeeper finds nothing left, and an id without a token was kept as it is
			if r := gatekeeperHit(back, ""); r != "" {
				t.Errorf("%s: the gatekeeper still finds %s", id, r)
			}
			if !found && len(out[0].Redactions) != 0 {
				t.Errorf("%s: redacted an id with no token", id)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
