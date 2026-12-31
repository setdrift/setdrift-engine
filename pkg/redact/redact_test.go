// tests the redaction of core Secrets, that no value survives in any form and the placeholders keep the shape the API server needs

package redact_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// check that an object redacted as it was listed comes out of the redact stage as it went in, its redactions recorded once
func TestObjectOnce(t *testing.T) {
	obj := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": "db"},
		"data":       map[string]any{"password": "aHVudGVyMg=="},
	}})
	// invoking Object as a collector does, then the stage, both defined in redact.go
	redact.Object(obj)
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{obj}); err != nil {
		t.Fatal(err)
	}
	// checking if the stage redacted it again
	if !obj.Redacted || len(obj.Redactions) != 1 {
		t.Fatalf("redacted %v, %d redactions, want true and 1", obj.Redacted, len(obj.Redactions))
	}
}

// check that a Secret's value is gone from data, stringData and the last-applied annotation, in plain text and in base64
func TestSecretValuesNeverSurvive(t *testing.T) {
	const secret = "hunter2"
	// a Secret holding the value in data, stringData and the last-applied annotation
	obj := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name": "db",
			"annotations": map[string]any{
				"kubectl.kubernetes.io/last-applied-configuration": `{"stringData":{"password":"` + secret + `"}}`,
			},
		},
		"data":       map[string]any{"password": "aHVudGVyMg=="},
		"stringData": map[string]any{"token": secret},
	}})

	// invoking Process to redact the Secret, its defined in redact.go
	out, _, err := redact.SecretRedactor{}.Process(context.Background(), []*resource.Object{obj})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(out[0].Object)
	if err != nil {
		t.Fatal(err)
	}
	// checking that the value is gone in plain text and in base64
	for _, leaked := range []string{secret, "aHVudGVyMg=="} {
		// checking if the object still holds this form of the value
		if strings.Contains(string(b), leaked) {
			t.Errorf("redacted object still contains %q: %s", leaked, b)
		}
	}
	// checking if there are three redactions, data, stringData and the annotation
	if got := len(out[0].Redactions); got != 3 {
		t.Errorf("got %d redaction records, want 3", got)
	}
}

// check that a custom resource keeps only the shape of its last-applied annotation, its fields and list lengths, never a value, and a ConfigMap keeps nothing of it
func TestLastAppliedShape(t *testing.T) {
	const secret = "hunter2"
	last := `{"apiVersion":"acme.example/v1","kind":"Cart","spec":{"token":"` + secret + `","tiers":[{"name":"gold"},{"name":"silver"}]}}`
	cart := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "acme.example/v1", "kind": "Cart",
		"metadata": map[string]any{"name": "shop", "annotations": map[string]any{"kubectl.kubernetes.io/last-applied-configuration": last}},
	}})
	cm := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "shop", "annotations": map[string]any{"kubectl.kubernetes.io/last-applied-configuration": last}},
	}})
	// invoking Process on both, its defined in redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{cart, cm}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(cart.AppliedShape)
	want := `{"apiVersion":true,"kind":true,"spec":{"tiers":[{"name":true},{"name":true}],"token":true}}`
	// checking if the shape is kept without the values
	if string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	// checking if the ConfigMap kept anything of the annotation
	if cm.AppliedShape != nil || cm.LastApplied != nil {
		t.Errorf("a ConfigMap kept its last-applied annotation")
	}
	// an add-on manager's Reconcile ConfigMap keeps the shape, for the fields the add-on manager puts back, never a value
	rc := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": "shop", "labels": map[string]any{"addonmanager.kubernetes.io/mode": "Reconcile"},
			"annotations": map[string]any{"kubectl.kubernetes.io/last-applied-configuration": `{"apiVersion":"v1","kind":"ConfigMap","data":{"token":"` + secret + `"}}`}},
	}})
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{rc}); err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(rc.AppliedShape); string(b) != `{"apiVersion":true,"data":{"token":true},"kind":true}` || rc.LastApplied != nil {
		t.Errorf("Reconcile ConfigMap kept %s and copy %v, want only the shape", b, rc.LastApplied)
	}
}

// check that a Pod keeps only its probes' port names from the last-applied annotation, no env value and no copy of the annotation
func TestLastAppliedProbePortNames(t *testing.T) {
	const secret = "hunter2"
	// a secret-like value that isnt a valid port name, too long and with characters a port name cant hold, and neither it nor P@ssw0rd! is kept as a port name below
	const long = "ghp_Q9x2LmN8vB4tR7yK1wZ3pH6jD0fS5aE2cU8iO4nM7qT1rV9bX3gY6hJ0kL5zW2sA8dF4eG7uI1oP3mN6bV9cX2zQ5w"
	last := `{"apiVersion":"v1","kind":"Pod","spec":{"containers":[{"name":"app","env":[{"name":"TOKEN","value":"` + secret + `"}],` +
		`"readinessProbe":{"httpGet":{"path":"/ready","port":8080}},"startupProbe":{"httpGet":{"path":"/ready","port":"http"}},"livenessProbe":{"tcpSocket":{"port":"admin"}}},` +
		`{"name":"worker","readinessProbe":{"httpGet":{"path":"/ready","port":"P@ssw0rd!"}},"livenessProbe":{"tcpSocket":{"port":"` + long + `"}}}]}}`
	pod := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{"name": "shop", "annotations": map[string]any{"kubectl.kubernetes.io/last-applied-configuration": last}},
	}})
	// invoking Process, its defined in redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{pod}); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(pod.ProbePortNames)
	// checking if only the named ports are kept, and nothing else of the annotation
	if want := `{"app/livenessProbe":"admin","app/startupProbe":"http"}`; string(b) != want {
		t.Errorf("got  %s\nwant %s", b, want)
	}
	if pod.LastApplied != nil || pod.AppliedShape != nil || strings.Contains(string(b), secret) || strings.Contains(string(b), "P@ss") || strings.Contains(string(b), long[:20]) {
		t.Errorf("a Pod kept more of its last-applied annotation than its probe port names")
	}
}

// check that a ConfigMap value that isnt a secret is left as it was
func TestNonSecretDataKept(t *testing.T) {
	obj := resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "cm"},
		"data":       map[string]any{"LOG_LEVEL": "info"},
	}})
	// invoking Process on a ConfigMap with no secret value, its defined in redact.go
	out, _, err := redact.SecretRedactor{}.Process(context.Background(), []*resource.Object{obj})
	if err != nil {
		t.Fatal(err)
	}
	// checking if the ConfigMap value changed
	if v, _, _ := unstructured.NestedString(out[0].Object, "data", "LOG_LEVEL"); v != "info" {
		t.Errorf("ConfigMap data changed to %q", v)
	}
}

// secretObj builds a Secret of the given type with the given data, for the tests below
func secretObj(typ string, data map[string]any) *resource.Object {
	return resource.New(&unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       typ,
		"metadata":   map[string]any{"name": "s", "namespace": "shop"},
		"data":       data,
	}})
}

// check that image pull secrets get a valid JSON placeholder, as the API server requires, keeping no part of the value, not even the registry hosts
func TestImagePullSecretPlaceholders(t *testing.T) {
	const creds = `"username":"ci","password":"hunter2","auth":"Y2k6aHVudGVyMg=="`
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	// going through a dockerconfigjson naming two registries, a dockercfg, and a value thats not JSON
	for _, tc := range []struct {
		typ, key, value, want string
	}{
		{"kubernetes.io/dockerconfigjson", ".dockerconfigjson",
			`{"auths":{"111122223333.dkr.ecr.us-east-1.amazonaws.com":{` + creds + `},"ghcr.io":{` + creds + `}}}`,
			redact.DockerConfigJSONPlaceholder},
		{"kubernetes.io/dockercfg", ".dockercfg",
			`{"ghcr.io":{` + creds + `}}`,
			redact.DockerCfgPlaceholder},
		{"kubernetes.io/dockerconfigjson", ".dockerconfigjson", "not json", redact.DockerConfigJSONPlaceholder},
	} {
		o := secretObj(tc.typ, map[string]any{tc.key: enc(tc.value)})
		// invoking Process to redact the Secret, its defined in redact.go
		if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
			t.Fatal(err)
		}
		// decoding the placeholder from base64
		got, err := base64.StdEncoding.DecodeString(o.Object["data"].(map[string]any)[tc.key].(string))
		if err != nil {
			t.Fatal(err)
		}
		// checking if the placeholder is the expected one
		if string(got) != tc.want {
			t.Errorf("%s: got %s, want %s", tc.typ, got, tc.want)
		}
		// checking if the placeholder names a registry host
		if strings.Contains(string(got), "ghcr.io") || strings.Contains(string(got), "dkr.ecr") {
			t.Errorf("%s: the placeholder keeps a registry host: %s", tc.typ, got)
		}
		// checking if the placeholder is valid JSON
		if !json.Valid(got) {
			t.Errorf("%s: placeholder is not valid JSON: %s", tc.typ, got)
		}
		// checking if the key got one redaction
		if len(o.Redactions) != 1 {
			t.Errorf("%s: %d redactions, want 1", tc.typ, len(o.Redactions))
		}
	}
}

// check that a service account token's data is removed rather than redacted, since the token controller writes all of it, so the Secret stays applicable
func TestServiceAccountTokenData(t *testing.T) {
	o := secretObj("kubernetes.io/service-account-token", map[string]any{"token": "ZXlKaGJHY2lPaUpT", "ca.crt": "LS0t"})
	// invoking Process to redact a service account token Secret, its defined in redact.go
	if _, _, err := (redact.SecretRedactor{}).Process(context.Background(), []*resource.Object{o}); err != nil {
		t.Fatal(err)
	}
	// checking if the data is still there or any redaction was recorded
	if _, ok := o.Object["data"]; ok || len(o.Redactions) != 0 {
		t.Errorf("data %v, redactions %v: want no data and no redactions", o.Object["data"], o.Redactions)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
