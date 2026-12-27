// tests that every scalar of an object is searched, kind, apiVersion, metadata and status included, and that an object with a kind thats not a string is searched as a document
// and that an object with a credential in a field that names it is kept out, not renamed

package redact_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// scalarCases are objects with a credential in a field the redactor used to skip, each with the path it must report
var scalarCases = []struct {
	name, manifest, path string
}{
	{"kind not a string", `{"apiVersion":"v1","kind":{"password":"Hunter2Hunter2"},"metadata":{"name":"shop"}}`, "kind.password"},
	{"apiVersion", `{"apiVersion":"AKIAIOSFODNN7EXAMPLE","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme"}}`, "apiVersion"},
	{"label", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme","labels":{"k":"AKIAIOSFODNN7EXAMPLE"}}}`, "metadata.labels.k"},
	{"annotation beside one thats not a string", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme","annotations":{"a":"AKIAIOSFODNN7EXAMPLE","b":{"c":1}}}}`, "metadata.annotations.a"},
	{"status", `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"shop","namespace":"acme"},"status":{"k":"AKIAIOSFODNN7EXAMPLE"}}`, "status.k"},
	{"list item with no apiVersion", `{"password":"Hunter2Hunter2"}`, "password"},
	{"list item with a kind only", `{"kind":"ConfigMap","password":"Hunter2Hunter2"}`, "password"},
	{"top-level field a kind doesnt have", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme"},"password":"Hunter2Hunter2"}`, "password"},
}

// check that Scan finds each value, by its path
func TestScanEveryScalar(t *testing.T) {
	for _, c := range scalarCases {
		t.Run(c.name, func(t *testing.T) {
			var m map[string]any
			if err := json.Unmarshal([]byte(c.manifest), &m); err != nil {
				t.Fatal(err)
			}
			var got []string
			// collecting the path of each hit
			for _, h := range redact.Scan(m) {
				got = append(got, h.Path)
			}
			if !slices.Contains(got, c.path) {
				t.Errorf("hits = %v, want %s", got, c.path)
			}
		})
	}
}

// check that the redactor an export runs replaces each value and records it, so the object is kept out of the applied set
// a value in apiVersion keeps the whole object out instead, TestIdentityKeptOut checks it
func TestRedactEveryScalar(t *testing.T) {
	for _, c := range scalarCases {
		// checking if its in a field that names the object
		if c.path == "apiVersion" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			// invoking process to run the redactor, its defined in embedded_test.go
			o := process(t, c.manifest)
			b, err := json.Marshal(o.Object)
			if err != nil {
				t.Fatal(err)
			}
			// checking if the value is gone and its path recorded
			if strings.Contains(string(b), "Hunter2") || strings.Contains(string(b), "AKIAIOSFODNN7EXAMPLE") {
				t.Errorf("value kept: %s", b)
			}
			if !slices.Contains(paths(o), c.path) {
				t.Errorf("redactions = %v, want %s", paths(o), c.path)
			}
		})
	}
}

// check that names, labels and status values that only look odd stay, a name never makes a value a secret in metadata or status
func TestEveryScalarKeepsPlainValues(t *testing.T) {
	o := process(t, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"shop","namespace":"acme","labels":{"password":"Hunter2Hunter2","pod-template-hash":"5d8f9c7b6d"},"uid":"0b6f3a52-6c1e-4e5f-9a3b-2f6c1d7e8a90"},"status":{"token":"Hunter2Hunter2","observedGeneration":3}}`)
	// checking if nothing was redacted
	if len(o.Redactions) != 0 {
		t.Errorf("redactions = %v, want none", paths(o))
	}
}

// slackToken is a fake Slack bot token, split so the secret scan doesnt take this file for one
const slackToken = "xoxb-" + "123456789012-1234567890123-abcdefghijklmnopqrstuvwx"

// identityCases are objects with a credential in a field that names them, each with the field
var identityCases = []struct {
	name, manifest, field string
}{
	{"apiVersion", `{"apiVersion":"AKIAIOSFODNN7EXAMPLE","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme"}}`, "apiVersion"},
	{"kind", `{"apiVersion":"v1","kind":"AKIAIOSFODNN7EXAMPLE","metadata":{"name":"shop","namespace":"acme"}}`, "kind"},
	{"name", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + slackToken + `","namespace":"acme"}}`, "metadata.name"},
	{"namespace", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"` + slackToken + `"}}`, "metadata.namespace"},
	{"generateName", `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"shop-x2k4p","namespace":"acme","generateName":"` + slackToken + `-"}}`, "metadata.generateName"},
	{"secret name", `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"` + slackToken + `","namespace":"acme"},"data":{"a":"eA=="}}`, "metadata.name"},
}

// check that an object with a credential in a field that names it is kept out with a finding that names the field, never the value, and the field isnt replaced
func TestIdentityKeptOut(t *testing.T) {
	for _, c := range identityCases {
		t.Run(c.name, func(t *testing.T) {
			u := &unstructured.Unstructured{}
			if err := json.Unmarshal([]byte(c.manifest), &u.Object); err != nil {
				t.Fatal(err)
			}
			o := resource.New(u)
			out, findings, err := redact.SecretRedactor{}.Process(context.Background(), []*resource.Object{o})
			if err != nil {
				t.Fatal(err)
			}
			// checking if the object was kept out, with one finding that names the field and not the value
			if len(out) != 0 {
				t.Errorf("kept %d objects, want none", len(out))
			}
			if len(findings) != 1 || findings[0].Code != redact.SecretInName || !strings.Contains(findings[0].Message, c.field+" (") {
				t.Fatalf("findings = %v, want one %s naming %s", findings, redact.SecretInName, c.field)
			}
			b, err := json.Marshal(findings[0])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), "AKIAIOSFODNN7EXAMPLE") || strings.Contains(string(b), "xoxb-") {
				t.Errorf("the finding holds the value: %s", b)
			}
			// checking if the field was left as it was, a replaced name would merge it with another
			if strings.Contains(fmt.Sprint(o.Object), redact.Placeholder) {
				t.Errorf("a field was replaced: %v", o.Object)
			}
			// checking if Scan finds it by the same path
			var m map[string]any
			if err := json.Unmarshal([]byte(c.manifest), &m); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, h := range redact.Scan(m) {
				got = append(got, h.Path)
			}
			if !slices.Contains(got, c.field) {
				t.Errorf("scan hits = %v, want %s", got, c.field)
			}
		})
	}
}

// check that names shaped like a bootstrap token, as an Event's are, keep their objects, each one apart, and that the other patterns still find a credential in an owner's name
func TestNamesKeepBootstrapShape(t *testing.T) {
	var objs []*resource.Object
	// two ConfigMaps whose names have the shape, and an Event, each with a uid, a resourceVersion and an owner of that shape
	for _, n := range []string{"worker.181c3a2b4d5e6f70", "runner.181c3a2b4d5e6f71"} {
		u := &unstructured.Unstructured{}
		m := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + n + `","namespace":"acme","generateName":"` + n + `","uid":"abcdef.0123456789abcdef","resourceVersion":"abcdef.0123456789abcdef",` +
			`"ownerReferences":[{"apiVersion":"v1","kind":"ConfigMap","name":"` + n + `","uid":"0b6f3a52-6c1e-4e5f-9a3b-2f6c1d7e8a90"}]}}`
		if err := json.Unmarshal([]byte(m), &u.Object); err != nil {
			t.Fatal(err)
		}
		objs = append(objs, resource.New(u))
	}
	out, findings, err := redact.SecretRedactor{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// checking if both were kept, as they were
	if len(out) != 2 || len(findings) != 0 {
		t.Fatalf("kept %d objects with findings %v, want both and none", len(out), findings)
	}
	for _, o := range out {
		if len(o.Redactions) != 0 || o.GetName() == redact.Placeholder {
			t.Errorf("%s: redactions = %v, want none", o.GetName(), paths(o))
		}
	}
	// a Slack token as an owner's name is still found
	o := process(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme","ownerReferences":[{"apiVersion":"v1","kind":"X","name":"`+slackToken+`"}]}}`)
	if !slices.Contains(paths(o), "metadata.ownerReferences[0].name") {
		t.Errorf("redactions = %v, want the owner's name", paths(o))
	}
	// a label value of that shape is still a bootstrap token
	o = process(t, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme","labels":{"k":"abcdef.0123456789abcdef"}}}`)
	if !slices.Contains(paths(o), "metadata.labels.k") {
		t.Errorf("redactions = %v, want the label", paths(o))
	}
}

// check that metadata and status get the decode and assignment checks spec gets, a key in base64, and a key run into a word
func TestMetadataStatusDecoded(t *testing.T) {
	values := map[string]string{
		"base64 AWS key":     base64.StdEncoding.EncodeToString([]byte("aws_access_key_id = AKIAIOSFODNN7EXAMPLE\n")),
		"base64 PEM":         base64.StdEncoding.EncodeToString([]byte("-----BEGIN RSA PRIVATE " + "KEY-----\nMIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\n-----END RSA PRIVATE KEY-----\n")),
		"AWS key and a word": "AKIAIOSFODNN7EXAMPLE_backup",
		"assignment":         "password=Hunter2Hunter2",
	}
	for name, v := range values {
		for _, where := range []string{"metadata.labels.k", "metadata.annotations.k", "status.k"} {
			t.Run(name+" in "+where, func(t *testing.T) {
				obj := map[string]any{"apiVersion": "acme.io/v1", "kind": "Shop", "metadata": map[string]any{"name": "shop", "namespace": "acme"}}
				md := obj["metadata"].(map[string]any)
				switch where {
				case "metadata.labels.k":
					md["labels"] = map[string]any{"k": v}
				case "metadata.annotations.k":
					md["annotations"] = map[string]any{"k": v}
				case "status.k":
					obj["status"] = map[string]any{"k": v}
				}
				o := resource.New(&unstructured.Unstructured{Object: obj})
				if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
					t.Fatal(err)
				}
				if !slices.Contains(paths(o), where) {
					t.Errorf("redactions = %v, want %s", paths(o), where)
				}
			})
		}
	}
}

// check that Argo CD's tracking id is kept in a document with a kind but no apiVersion, as in one with both
func TestTrackingIDWithoutAPIVersion(t *testing.T) {
	for _, m := range []string{
		`{"kind":"ExternalSecret","metadata":{"name":"shop","namespace":"acme","annotations":{"argocd.argoproj.io/tracking-id":"shop:external-secrets.io/ExternalSecret:acme/shop"}}}`,
		`{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"name":"shop","namespace":"acme","annotations":{"argocd.argoproj.io/tracking-id":"shop:external-secrets.io/ExternalSecret:acme/shop"}}}`,
	} {
		var obj map[string]any
		if err := json.Unmarshal([]byte(m), &obj); err != nil {
			t.Fatal(err)
		}
		if hits := redact.Scan(obj); len(hits) != 0 {
			t.Errorf("%s: hits = %v, want none", m, hits)
		}
	}
}

// trackingTokenCases are Argo CD tracking ids in the usual form with a Slack token as one part, the app, the namespace or the name
var trackingTokenCases = map[string]string{
	"app":       slackToken + ":apps/Deployment:acme/shop",
	"namespace": "shop:apps/Deployment:" + slackToken + "/shop",
	"name":      "shop:apps/Deployment:acme/" + slackToken,
}

// check that a tracking id with a credential in one of its parts is judged as any annotation is, with or without an apiVersion, by the redactor and by Scan
func TestTrackingIDWithToken(t *testing.T) {
	for part, id := range trackingTokenCases {
		for _, api := range []string{`"apiVersion":"apps/v1",`, ""} {
			m := `{` + api + `"kind":"Deployment","metadata":{"name":"shop","namespace":"acme","annotations":{"argocd.argoproj.io/tracking-id":"` + id + `"}}}`
			t.Run(part+" "+api, func(t *testing.T) {
				// invoking process to run the redactor, its defined in embedded_test.go
				o := process(t, m)
				b, err := json.Marshal(o.Object)
				if err != nil {
					t.Fatal(err)
				}
				// checking if the token is gone and the annotation recorded
				if strings.Contains(string(b), "xoxb-") {
					t.Errorf("token kept: %s", b)
				}
				if !slices.Contains(paths(o), "metadata.annotations.argocd.argoproj.io/tracking-id") {
					t.Errorf("redactions = %v, want the tracking id", paths(o))
				}
				var obj map[string]any
				if err := json.Unmarshal([]byte(m), &obj); err != nil {
					t.Fatal(err)
				}
				// checking if Scan finds it too
				if hits := redact.Scan(obj); len(hits) == 0 {
					t.Error("scan found nothing")
				}
			})
		}
	}
}

// check that the objects of a namespace whose name holds a credential, and the Namespace, get one finding that counts them, and an object elsewhere its own
func TestNamespaceKeptOutOnce(t *testing.T) {
	var objs []*resource.Object
	for _, m := range []string{
		`{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"` + slackToken + `"}}`,
		`{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"shop","namespace":"` + slackToken + `"}}`,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"` + slackToken + `"}}`,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"AKIAIOSFODNN7EXAMPLE","namespace":"` + slackToken + `"}}`,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"AKIAIOSFODNN7EXAMPLE","namespace":"acme"}}`,
		`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop","namespace":"acme"}}`,
	} {
		u := &unstructured.Unstructured{}
		if err := json.Unmarshal([]byte(m), &u.Object); err != nil {
			t.Fatal(err)
		}
		objs = append(objs, resource.New(u))
	}
	out, findings, err := redact.SecretRedactor{}.Process(context.Background(), objs)
	if err != nil {
		t.Fatal(err)
	}
	// checking if only the plain ConfigMap was kept, with a finding for the namespace counting its four and one for the ConfigMap elsewhere
	if len(out) != 1 || len(findings) != 2 {
		t.Fatalf("kept %d objects with %d findings, want 1 and 2", len(out), len(findings))
	}
	if f := findings[0]; f.Count != 4 || f.Namespace != "" || !slices.Equal(f.Kinds, []string{"ConfigMap", "Namespace", "ServiceAccount"}) || !strings.HasPrefix(f.Message, "4 objects were left out") {
		t.Errorf("namespace finding = %v", f)
	}
	if f := findings[1]; f.Count != 1 || f.Namespace != "acme" || !strings.HasPrefix(f.Message, "an object was left out") {
		t.Errorf("ConfigMap finding = %v", f)
	}
	b, err := json.Marshal(findings)
	if err != nil {
		t.Fatal(err)
	}
	// checking if no finding holds a value
	if strings.Contains(string(b), "AKIAIOSFODNN7EXAMPLE") || strings.Contains(string(b), "xoxb-") {
		t.Errorf("a finding holds the value: %s", b)
	}
}

// check that a Namespace kind of another group, whose name holds a credential, is an object to rename, not a namespace
func TestOtherGroupNamespaceKeptOut(t *testing.T) {
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(`{"apiVersion":"acme.io/v1","kind":"Namespace","metadata":{"name":"`+slackToken+`","namespace":"acme"}}`), &u.Object); err != nil {
		t.Fatal(err)
	}
	_, findings, err := redact.SecretRedactor{}.Process(context.Background(), []*resource.Object{resource.New(u)})
	if err != nil {
		t.Fatal(err)
	}
	// checking if its one finding that says to rename the object and shows its namespace, which holds none
	if len(findings) != 1 || !strings.HasSuffix(findings[0].Message, "rename the object") || findings[0].Namespace != "acme" {
		t.Errorf("findings = %v", findings)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
