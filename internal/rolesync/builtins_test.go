// tests the structural subset rule against the built-in types of a real API server, kind's v1.30, and real CRDs: which become readable on their own and which stay opt-in

package rolesync

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

// builtinsPath holds the built-in types kind's v1.30 API server serves, as LoadBuiltins reads them; BUILTINS_KUBECONFIG and -update write it again
const builtinsPath = "testdata/builtins-v1.30.json"

// testBuiltins reads the built-in types, from the cluster BUILTINS_KUBECONFIG names with -update, writing them to builtinsPath, else from builtinsPath
func testBuiltins(t *testing.T) *Builtins {
	t.Helper()
	if kc := os.Getenv("BUILTINS_KUBECONFIG"); kc != "" && *update {
		cfg, err := clientcmd.BuildConfigFromFlags("", kc)
		if err != nil {
			t.Fatal(err)
		}
		c, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		b, err := LoadBuiltins(t.Context(), c.Discovery().RESTClient())
		if err != nil {
			t.Fatal(err)
		}
		out, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(builtinsPath, out, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(builtinsPath)
	if err != nil {
		t.Fatal(err)
	}
	var b Builtins
	if err := json.Unmarshal(raw, &b); err != nil {
		t.Fatal(err)
	}
	return NewBuiltins(b.Schemas, b.Roots)
}

// readCRDs reads every CustomResourceDefinition in a YAML file of one or more documents
func readCRDs(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for _, doc := range bytes.Split(raw, []byte("\n---")) {
		var crd map[string]any
		if err := yaml.Unmarshal(doc, &crd); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if crd["kind"] != "CustomResourceDefinition" {
			continue
		}
		meta, _ := crd["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		out[name] = crd
	}
	return out
}

// the real CRDs the subset rule is tested on: cert-manager's Certificate and Issuer and Karpenter's NodePool from pkg/normalize's fixtures,
// and, with their descriptions taken out, Gateway API v1.2.1's HTTPRoute and prometheus-operator v0.79.2's ServiceMonitor and PodMonitor, both Apache-2.0
var fixtureCRDs = map[string]string{
	"certificates.cert-manager.io":          "../../pkg/normalize/testdata/crds/cert-manager-certificates.yaml",
	"issuers.cert-manager.io":               "../../pkg/normalize/testdata/crds/cert-manager-issuers.yaml",
	"nodepools.karpenter.sh":                "../../pkg/normalize/testdata/crds/karpenter-nodepools.yaml",
	"httproutes.gateway.networking.k8s.io":  "testdata/crds/httproutes.json",
	"servicemonitors.monitoring.coreos.com": "testdata/crds/servicemonitors.json",
	"podmonitors.monitoring.coreos.com":     "testdata/crds/podmonitors.json",
}

// check each real CRD's reason without the built-in types and with them: NodePool turns readable, since its labels, annotations, taints and requirements are
// a pod template's and a node's; Certificate stays opt-in for its literal keystore password, Issuer for its bytes and its webhook's config of any value,
// HTTPRoute for its header matches' name and value, and the monitors for the type beside their authorization's credentials, then for oauth2's endpointParams
func TestCheckCRDFixtures(t *testing.T) {
	b := testBuiltins(t)
	for name, c := range map[string]struct{ strict, subset string }{
		"certificates.cert-manager.io": {"credential-like field spec.keystores.jks.password in v1", "credential-like field spec.keystores.jks.password in v1"},
		"issuers.cert-manager.io":      {"unstructured, it takes encoded bytes at spec.acme.caBundle in v1", "unstructured, it takes encoded bytes at spec.acme.caBundle in v1"},
		"nodepools.karpenter.sh":       {"unstructured, it takes any key with a string value at spec.template.metadata.annotations in v1", ""},
		"httproutes.gateway.networking.k8s.io": {"unstructured, it takes a list of names and values at spec.rules[].backendRefs[].filters[].requestHeaderModifier.add[] in v1",
			"unstructured, it takes a list of names and values at spec.rules[].matches[].headers[] in v1"},
		"servicemonitors.monitoring.coreos.com": {"credential-like field spec.endpoints[].authorization.credentials.key in v1", "credential-like field spec.endpoints[].authorization.type in v1"},
		"podmonitors.monitoring.coreos.com": {"credential-like field spec.podMetricsEndpoints[].authorization.credentials.key in v1",
			"credential-like field spec.podMetricsEndpoints[].authorization.type in v1"},
	} {
		crd := readCRDs(t, fixtureCRDs[name])[name]
		if crd == nil {
			t.Fatalf("%s isn't in %s", name, fixtureCRDs[name])
		}
		if got := CheckCRD(crd, nil); got != c.strict {
			t.Errorf("%s without the built-in types: got %q, want %q", name, got, c.strict)
		}
		if got := CheckCRD(crd, b); got != c.subset {
			t.Errorf("%s with the built-in types: got %q, want %q", name, got, c.subset)
		}
	}
	// the Issuer's boolean named like a credential isn't what keeps it opt-in
	if got := CheckCRD(readCRDs(t, fixtureCRDs["issuers.cert-manager.io"])["issuers.cert-manager.io"], b); strings.Contains(got, "disableAccountKeyGeneration") {
		t.Errorf("Issuer's boolean was taken for a credential: %s", got)
	}
}

// check what the subset rule takes out of the check, a subtree shaped like a built-in type the agent reads, and what it doesn't:
// a leaf, a literal password, a pointer's fields shaped like an EnvVar, an unknown name and value list, a Toleration-shaped {key, value}, and a type only TokenRequest has
func TestCheckCRDBuiltins(t *testing.T) {
	b := testBuiltins(t)
	podTemplate := `"template":{"type":"object","properties":{"metadata":{"type":"object","properties":{"labels":{"type":"object","additionalProperties":{"type":"string"}},
		"annotations":{"type":"object","additionalProperties":{"type":"string"}}}},"spec":{"type":"object","properties":{"containers":{"type":"array","items":{"type":"object",
		"properties":{"name":{"type":"string"},"image":{"type":"string"},"env":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"value":{"type":"string"},
		"valueFrom":{"type":"object","properties":{"secretKeyRef":{"type":"object","properties":{"name":{"type":"string"},"key":{"type":"string"},"optional":{"type":"boolean"}}}}}}}},
		"resources":{"type":"object","properties":{"limits":{"type":"object","additionalProperties":{"x-kubernetes-int-or-string":true}}}}}}},
		"nodeSelector":{"type":"object","additionalProperties":{"type":"string"}}}}}}`
	for _, c := range []struct {
		name, spec, want string
	}{
		{"pod template", `{"type":"object","properties":{` + podTemplate + `}}`, ""},
		{"env", `{"type":"object","properties":{"env":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"value":{"type":"string"}}}}}}`, ""},
		{"labels and annotations", `{"type":"object","properties":{"podMetadata":{"type":"object","properties":{"labels":{"type":"object","additionalProperties":{"type":"string"}},
			"annotations":{"type":"object","additionalProperties":{"type":"string"}}}}}}`, ""},
		{"resources", `{"type":"object","properties":{"resources":{"type":"object","properties":{"requests":{"type":"object","additionalProperties":{"x-kubernetes-int-or-string":true}}}}}}`, ""},
		{"taints by shape", `{"type":"object","properties":{"startupTaints":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"},
			"effect":{"type":"string","enum":["NoSchedule"]}}}}}}`, ""},
		{"selector named password", `{"type":"object","properties":{"basicAuth":{"type":"object","properties":{"password":{"type":"object","properties":{"name":{"type":"string"},
			"key":{"type":"string"},"optional":{"type":"boolean"}}}}}}}`, ""},
		{"password", `{"type":"object","properties":{"auth":{"type":"object","properties":{"password":{"type":"string"}}}}}`, "credential-like field spec.auth.password in v1"},
		{"password beside a template", `{"type":"object","properties":{` + podTemplate + `,"password":{"type":"string"}}}`, "credential-like field spec.password in v1"},
		{"pointer shaped like an env var", `{"type":"object","properties":{"secretRef":{"type":"object","properties":{"name":{"type":"string"},"value":{"type":"string"}}}}}`,
			"credential-like field spec.secretRef.value in v1"},
		{"pointer data", `{"type":"object","properties":{"credentialsRef":{"type":"object","properties":{"data":{"type":"string"}}}}}`, "credential-like field spec.credentialsRef.data in v1"},
		{"unknown name and value list", `{"type":"object","properties":{"helm":{"type":"object","properties":{"parameters":{"type":"array","items":{"type":"object",
			"properties":{"name":{"type":"string"},"value":{"type":"string"},"forceString":{"type":"boolean"}}}}}}}}`,
			"unstructured, it takes a list of names and values at spec.helm.parameters[] in v1"},
		{"key and value", `{"type":"object","properties":{"parameters":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string"},"value":{"type":"string"}}}}}}`,
			"unstructured, it takes a list of names and values at spec.parameters[] in v1"},
		{"token request status", `{"type":"object","properties":{"issued":{"type":"object","properties":{"token":{"type":"string"},"expirationTimestamp":{"type":"string"}}}}}`,
			"credential-like field spec.issued.token in v1"},
		{"a credential's object shaped like a built-in", `{"type":"object","properties":{"credentials":{"type":"object","properties":{"name":{"type":"string"},"image":{"type":"string"}}}}}`,
			"credential-like field spec.credentials.image in v1"},
		{"bytes in a template", `{"type":"object","properties":{"template":{"type":"object","properties":{"metadata":{"type":"object","properties":{"name":{"type":"string","format":"byte"}}}}}}}`,
			"unstructured, it takes encoded bytes at spec.template.metadata.name in v1"},
		{"unknown fields beside a template's fields", `{"type":"object","properties":{"template":{"type":"object","properties":{"metadata":{"type":"object",
			"x-kubernetes-preserve-unknown-fields":true,"properties":{"labels":{"type":"object","additionalProperties":{"type":"string"}}}}}}}}`,
			"unstructured, it keeps unknown fields at spec.template.metadata in v1"},
		{"node selector by its field", `{"type":"object","properties":{"nodeSelector":{"type":"object","additionalProperties":{"type":"string"}}}}`, ""},
		{"a built-in's shape under a credential", `{"type":"object","properties":{"auth":{"type":"object","properties":{"client":{"type":"object",
			"properties":{"name":{"type":"string"},"image":{"type":"string"}}}}}}}`, "credential-like field spec.auth.client.image in v1"},
		{"labels of lists", `{"type":"object","properties":{"podMetadata":{"type":"object","properties":{"labels":{"type":"object",
			"additionalProperties":{"type":"array","items":{"type":"string"}}}}}}}`, "unstructured, it takes any key with a string value at spec.podMetadata.labels in v1"},
		{"labels of int-or-strings", `{"type":"object","properties":{"podMetadata":{"type":"object","properties":{"labels":{"type":"object",
			"additionalProperties":{"x-kubernetes-int-or-string":true}}}}}}`, "unstructured, it takes any key with a string value at spec.podMetadata.labels in v1"},
		{"a field in a template's anyOf", `{"type":"object","properties":{"podMetadata":{"type":"object","properties":{"labels":{"type":"object",
			"additionalProperties":{"type":"string"}}},"anyOf":[{"properties":{"password":{"type":"string"}}}]}}}`, "credential-like field spec.podMetadata.password in v1"},
		{"a field in a template's not", `{"type":"object","properties":{"podMetadata":{"type":"object","properties":{"labels":{"type":"object",
			"additionalProperties":{"type":"string"}}},"not":{"properties":{"password":{"type":"string"}}}}}}`, "credential-like field spec.podMetadata.password in v1"},
		{"unknown fields in a template", `{"type":"object","properties":{"template":{"type":"object","properties":{"spec":{"type":"object","x-kubernetes-preserve-unknown-fields":true}}}}}`,
			"unstructured, it keeps unknown fields at spec.template.spec in v1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := CheckCRD(crdJSON(t, c.spec), b); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// check that the built-in types are those the chart's role reads: a kind's own fields never anchor, a ConfigMap's data,
// nor does a type only a resource the role doesn't read has, like TokenRequestStatus or a Secret's, and the reference types come from fields named like one
func TestBuiltinsIndex(t *testing.T) {
	b := testBuiltins(t)
	for _, want := range []string{"io.k8s.api.core.v1.PodTemplateSpec", "io.k8s.api.core.v1.EnvVar", "io.k8s.api.core.v1.ResourceRequirements",
		"io.k8s.apimachinery.pkg.apis.meta.v1.ObjectMeta", "io.k8s.api.core.v1.SecretKeySelector", "io.k8s.api.core.v1.Taint"} {
		if !b.anchors[want] {
			t.Errorf("%s isn't an anchor", want)
		}
	}
	for _, not := range []string{"io.k8s.api.core.v1.ConfigMap", "io.k8s.api.core.v1.Pod", "io.k8s.api.core.v1.Secret", "io.k8s.api.authentication.v1.TokenRequestStatus",
		"io.k8s.api.core.v1.Event"} {
		if b.anchors[not] {
			t.Errorf("%s is an anchor", not)
		}
	}
	for _, want := range []string{"io.k8s.api.core.v1.SecretKeySelector", "io.k8s.api.core.v1.ObjectReference", "io.k8s.apimachinery.pkg.apis.meta.v1.LabelSelector"} {
		if !b.pointers[want] {
			t.Errorf("%s isn't a reference type", want)
		}
	}
	for _, not := range []string{"io.k8s.api.core.v1.EnvVar", "io.k8s.api.core.v1.HostPathVolumeSource", "io.k8s.api.core.v1.AzureFileVolumeSource"} {
		if b.pointers[not] {
			t.Errorf("%s is a reference type", not)
		}
	}
	// a CRD's data map isn't a ConfigMap's
	if got := CheckCRD(crdJSON(t, `{"type":"object","properties":{"data":{"type":"object","additionalProperties":{"type":"string"}}}}`), b); got == "" {
		t.Error("a map named data was taken for a ConfigMap's")
	}
}

// fakeOpenAPI serves /openapi/v3 for one core document and one apps document, with a group the role doesn't read beside them, counting the requests
func fakeOpenAPI(t *testing.T, fail bool) (*httptest.Server, *int) {
	t.Helper()
	n := 0
	core := map[string]any{
		"paths": map[string]any{
			"/api/v1/namespaces/{namespace}/pods/{name}":       get("io.k8s.api.core.v1.Pod"),
			"/api/v1/namespaces/{namespace}/secrets/{name}":    get("io.k8s.api.core.v1.Secret"),
			"/api/v1/namespaces/{namespace}/pods/{name}/exec":  get("io.k8s.api.core.v1.Exec"),
			"/api/v1/watch/namespaces/{namespace}/pods/{name}": get("io.k8s.api.core.v1.Watch"),
			"/api/v1/namespaces/{namespace}/serviceaccounts":   get("io.k8s.api.core.v1.ServiceAccountList"),
		},
		"components": map[string]any{"schemas": map[string]any{
			"io.k8s.api.core.v1.Pod": map[string]any{"type": "object", "x-kubernetes-group-version-kind": []any{map[string]any{"kind": "Pod"}},
				"properties": map[string]any{"spec": map[string]any{"allOf": []any{map[string]any{"$ref": "#/components/schemas/io.k8s.api.core.v1.PodSpec"}}}}},
			"io.k8s.api.core.v1.PodSpec": map[string]any{"type": "object", "description": "a pod's", "properties": map[string]any{
				"nodeName": map[string]any{"type": "string"}}},
			"io.k8s.api.core.v1.Secret":             map[string]any{"type": "object", "properties": map[string]any{"data": map[string]any{"type": "object"}}},
			"io.k8s.api.core.v1.ServiceAccountList": map[string]any{"type": "object", "x-kubernetes-group-version-kind": []any{map[string]any{"kind": "ServiceAccountList"}}},
		}},
	}
	tokens := map[string]any{"paths": map[string]any{"/apis/authentication.k8s.io/v1/tokenreviews": get("io.k8s.api.authentication.v1.TokenReview")}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		var body any
		switch r.URL.Path {
		case "/openapi/v3":
			body = map[string]any{"paths": map[string]any{"api/v1": map[string]any{"serverRelativeURL": "/openapi/v3/api/v1?hash=1"},
				"apis/authentication.k8s.io/v1": map[string]any{"serverRelativeURL": "/openapi/v3/apis/authentication.k8s.io/v1?hash=2"}, "version": map[string]any{}}}
		case "/openapi/v3/api/v1":
			if fail {
				http.Error(w, "no", http.StatusForbidden)
				return
			}
			body = core
		default:
			body = tokens
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	return srv, &n
}

// get is an OpenAPI path whose get answers with a type
func get(ref string) map[string]any {
	return map[string]any{"get": map[string]any{"responses": map[string]any{"200": map[string]any{"content": map[string]any{
		"application/json": map[string]any{"schema": map[string]any{"$ref": "#/components/schemas/" + ref}}}}}}}
}

// restFor gives back a client for the fake server
func restFor(t *testing.T, srv *httptest.Server) rest.Interface {
	t.Helper()
	c, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	return c.Discovery().RESTClient()
}

// check that LoadBuiltins reads only the documents of the groups the role reads, takes a resource's own gets as roots, never a subresource, a watch
// or a resource the role doesn't read, follows the refs and drops descriptions, and that a document it can't read fails the load
func TestLoadBuiltins(t *testing.T) {
	srv, n := fakeOpenAPI(t, false)
	b, err := LoadBuiltins(t.Context(), restFor(t, srv))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"io.k8s.api.core.v1.Pod", "io.k8s.api.core.v1.ServiceAccountList"}; !slices.Equal(b.Roots, want) {
		t.Errorf("the roots are %v, want %v", b.Roots, want)
	}
	if b.Schemas["io.k8s.api.core.v1.Secret"] != nil || !b.anchors["io.k8s.api.core.v1.PodSpec"] || b.anchors["io.k8s.api.core.v1.Pod"] {
		t.Errorf("the types are %v, the anchors %v", slices.Sorted(maps.Keys(b.Schemas)), b.anchors)
	}
	if _, ok := b.Schemas["io.k8s.api.core.v1.PodSpec"]["description"]; ok {
		t.Error("a description was kept")
	}
	// the index and the core document, never authentication.k8s.io's
	if *n != 2 {
		t.Errorf("%d requests, want 2", *n)
	}
	bad, _ := fakeOpenAPI(t, true)
	if _, err := LoadBuiltins(t.Context(), restFor(t, bad)); err == nil {
		t.Error("a document that couldn't be read didn't fail the load")
	}
	c := &BuiltinsCache{Client: restFor(t, bad)}
	if c.Get() != nil {
		t.Error("the cache gave types it couldn't read")
	}
	c = &BuiltinsCache{Client: restFor(t, srv)}
	if c.Get() == nil || c.Get() != c.Get() {
		t.Error("the cache didn't keep the types it read")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
