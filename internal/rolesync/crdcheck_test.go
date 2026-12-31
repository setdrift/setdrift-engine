// tests which CRDs are granted on their own: structural schemas with no field named like a credential

package rolesync

import (
	"encoding/json"
	"strings"
	"testing"
)

// crdJSON gives back a CRD with one served version v1 whose openAPIV3Schema's spec is spec, as JSON decodes it
func crdJSON(t *testing.T, spec string) map[string]any {
	t.Helper()
	var out map[string]any
	doc := `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","spec":{"group":"shop.acme.example.com","names":{"plural":"orders","kind":"Order"},
	"versions":[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object","properties":{
	"metadata":{"type":"object"},"spec":` + spec + `,"status":{"type":"object","properties":{"phase":{"type":"string"}}}}}}}]}}`
	if err := json.Unmarshal([]byte(doc), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// check that a clean structural CRD passes, and each way a schema can hold anything, or a credential, fails with its reason and path
func TestCheckCRD(t *testing.T) {
	for _, c := range []struct {
		name, spec, want string
	}{
		{"structural", `{"type":"object","properties":{"items":{"type":"array","items":{"type":"object","properties":{"sku":{"type":"string"},"count":{"type":"integer"}}}},
			"tiers":{"type":"object","additionalProperties":{"type":"object","properties":{"replicas":{"type":"integer"}}}},"port":{"x-kubernetes-int-or-string":true},
			"passwordSecretRef":{"type":"object","properties":{"name":{"type":"string"},"key":{"type":"string"}}},
			"privateKey":{"type":"object","properties":{"algorithm":{"type":"string","enum":["RSA","ECDSA","Ed25519"]},"encoding":{"type":"string","enum":["PKCS1","PKCS8"]},
				"rotationPolicy":{"type":"string","enum":["Never","Always"]},"size":{"type":"integer"}}},
			"tls":{"type":"object","properties":{"secretRef":{"type":"object","properties":{"name":{"type":"string"},"key":{"type":"string"}}},"enabled":{"type":"boolean"}}},
			"credentials":{"type":"array","items":{"type":"object","properties":{"secretName":{"type":"string"}}}},
			"tokenTTL":{"type":"string"},"secretName":{"type":"string"}}}`, ""},
		{"preserve unknown", `{"type":"object","properties":{"values":{"type":"object","x-kubernetes-preserve-unknown-fields":true}}}`,
			"unstructured, it keeps unknown fields at spec.values in v1"},
		{"preserve unknown at spec", `{"type":"object","x-kubernetes-preserve-unknown-fields":true}`, "unstructured, it keeps unknown fields at spec in v1"},
		{"any field", `{"type":"object","additionalProperties":true}`, "unstructured, it takes any field at spec in v1"},
		{"any value", `{"type":"object","properties":{"extra":{"type":"object","additionalProperties":{}}}}`, "unstructured, it takes any value at spec.extra.* in v1"},
		{"any list item", `{"type":"object","properties":{"args":{"type":"array","items":{}}}}`, "unstructured, it takes any value at spec.args[] in v1"},
		{"data map", `{"type":"object","properties":{"template":{"type":"object","properties":{"env":{"type":"object","additionalProperties":{"type":"string"}}}}}}`,
			"unstructured, it takes any key with a string value at spec.template.env in v1"},
		{"string map", `{"type":"object","properties":{"labels":{"type":"object","additionalProperties":{"type":"string"}}}}`,
			"unstructured, it takes any key with a string value at spec.labels in v1"},
		{"string list map", `{"type":"object","properties":{"vars":{"type":"object","additionalProperties":{"type":"array","items":{"type":"string"}}}}}`,
			"unstructured, it takes any key with a string value at spec.vars in v1"},
		{"value map", `{"type":"object","properties":{"vars":{"type":"object","additionalProperties":{"type":"object","properties":{"value":{"type":"string"}}}}}}`,
			"unstructured, it takes any key with a value at spec.vars.* in v1"},
		{"env list", `{"type":"object","properties":{"env":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"value":{"type":"string"}}}}}}`,
			"unstructured, it takes a list of names and values at spec.env[] in v1"},
		{"helm parameters", `{"type":"object","properties":{"helm":{"type":"object","properties":{"parameters":{"type":"array","items":{"type":"object",
			"properties":{"name":{"type":"string"},"value":{"type":"string"},"forceString":{"type":"boolean"}}}}}}}}`,
			"unstructured, it takes a list of names and values at spec.helm.parameters[] in v1"},
		{"values blob", `{"type":"object","properties":{"helm":{"type":"object","properties":{"values":{"type":"string"}}}}}`,
			"unstructured, it takes a document at spec.helm.values in v1"},
		{"values yaml", `{"type":"object","properties":{"valuesYaml":{"type":"string"}}}`, "unstructured, it takes a document at spec.valuesYaml in v1"},
		{"untyped field", `{"type":"object","properties":{"extra":{}}}`, "unstructured, it takes any value at spec.extra in v1"},
		{"password object", `{"type":"object","properties":{"password":{"type":"object","properties":{"value":{"type":"string"}}}}}`,
			"credential-like field spec.password.value in v1"},
		{"tokens objects", `{"type":"object","properties":{"tokens":{"type":"array","items":{"type":"object","properties":{"value":{"type":"string"}}}}}}`,
			"credential-like field spec.tokens[].value in v1"},
		{"private key pem", `{"type":"object","properties":{"privateKey":{"type":"object","properties":{"pem":{"type":"string"}}}}}`,
			"credential-like field spec.privateKey.pem in v1"},
		{"credentials raw", `{"type":"object","properties":{"credentials":{"type":"object","properties":{"raw":{"type":"string"}}}}}`,
			"credential-like field spec.credentials.raw in v1"},
		{"tls key", `{"type":"object","properties":{"tls":{"type":"object","properties":{"key":{"type":"string"}}}}}`, "credential-like field spec.tls.key in v1"},
		{"credential list of strings", `{"type":"object","properties":{"credentials":{"type":"object","properties":{"keys":{"type":"array","items":{"type":"string"}}}}}}`,
			"credential-like field spec.credentials.keys[] in v1"},
		{"credential int or string", `{"type":"object","properties":{"apiKey":{"type":"object","properties":{"v":{"x-kubernetes-int-or-string":true}}}}}`,
			"credential-like field spec.apiKey.v in v1"},
		{"nested metadata", `{"type":"object","properties":{"metadata":{"type":"object","properties":{"password":{"type":"string"}}}}}`,
			"credential-like field spec.metadata.password in v1"},
		{"in oneOf", `{"type":"object","oneOf":[{"properties":{"token":{"type":"string"}}}]}`, "credential-like field spec.token in v1"},
		{"in allOf", `{"type":"object","allOf":[{"properties":{"secret":{"type":"string"}}}]}`, "credential-like field spec.secret in v1"},
		{"in not", `{"type":"object","not":{"properties":{"apiKey":{"type":"string"}}}}`, "credential-like field spec.apiKey in v1"},
		{"password", `{"type":"object","properties":{"auth":{"type":"object","properties":{"user":{"type":"string"},"password":{"type":"string"}}}}}`,
			"credential-like field spec.auth.password in v1"},
		{"api key", `{"type":"object","properties":{"api_key":{"type":"string"}}}`, "credential-like field spec.api_key in v1"},
		{"camel case", `{"type":"object","properties":{"clientSecret":{"type":"string"}}}`, "credential-like field spec.clientSecret in v1"},
		{"upper case", `{"type":"object","properties":{"DB-PASSWD":{"type":"string"}}}`, "credential-like field spec.DB-PASSWD in v1"},
		{"private key", `{"type":"object","properties":{"tls":{"type":"object","properties":{"private_key":{"type":"string"}}}}}`, "credential-like field spec.tls.private_key in v1"},
		{"cert key", `{"type":"object","properties":{"certKey":{"type":"string"}}}`, "credential-like field spec.certKey in v1"},
		{"tls key", `{"type":"object","properties":{"tlsKey":{"type":"string"}}}`, "credential-like field spec.tlsKey in v1"},
		{"connection string", `{"type":"object","properties":{"connectionString":{"type":"string"}}}`, "credential-like field spec.connectionString in v1"},
		{"sas", `{"type":"object","properties":{"storage":{"type":"object","properties":{"sas":{"type":"string"}}}}}`, "credential-like field spec.storage.sas in v1"},
		{"tokens list", `{"type":"object","properties":{"tokens":{"type":"array","items":{"type":"string"}}}}`, "credential-like field spec.tokens in v1"},
		{"credential map", `{"type":"object","properties":{"credentials":{"type":"object","additionalProperties":{"type":"string"}}}}`,
			"unstructured, it takes any key with a string value at spec.credentials in v1"},
		{"in a list", `{"type":"object","properties":{"users":{"type":"array","items":{"type":"object","properties":{"passphrase":{"type":"string"}}}}}}`,
			"credential-like field spec.users[].passphrase in v1"},
		{"in a map", `{"type":"object","properties":{"accounts":{"type":"object","additionalProperties":{"type":"object","properties":{"token":{"type":"string"}}}}}}`,
			"credential-like field spec.accounts.*.token in v1"},
		{"in anyOf", `{"type":"object","anyOf":[{"properties":{"apiKey":{"type":"string"}}}]}`, "credential-like field spec.apiKey in v1"},
		{"redacted away", `{"type":"object","properties":{"password":"[REDACTED]"}}`, "credential-like field spec.password in v1"},
		// under a field that points to a credential, only a reference's fields, pointers, enums and numbers pass
		{"pointer data", `{"type":"object","properties":{"credentialsRef":{"type":"object","properties":{"data":{"type":"string"}}}}}`,
			"credential-like field spec.credentialsRef.data in v1"},
		{"pointer value", `{"type":"object","properties":{"secretRef":{"type":"object","properties":{"value":{"type":"string"}}}}}`,
			"credential-like field spec.secretRef.value in v1"},
		{"pointer name and data", `{"type":"object","properties":{"secretRef":{"type":"object","properties":{"name":{"type":"string"},"data":{"type":"string"}}}}}`,
			"credential-like field spec.secretRef.data in v1"},
		{"pointer key alone", `{"type":"object","properties":{"tlsRef":{"type":"object","properties":{"key":{"type":"string"}}}}}`,
			"credential-like field spec.tlsRef.key in v1"},
		{"pointer list", `{"type":"object","properties":{"secretRefs":{"type":"array","items":{"type":"object","properties":{"value":{"type":"string"}}}}}}`,
			"credential-like field spec.secretRefs[].value in v1"},
		{"pointer nested", `{"type":"object","properties":{"secretRef":{"type":"object","properties":{"from":{"type":"object","properties":{"raw":{"type":"string"}}}}}}}`,
			"credential-like field spec.secretRef.from.raw in v1"},
		{"existing token", `{"type":"object","properties":{"auth":{"type":"object","properties":{"existingToken":{"type":"string"}}}}}`,
			"credential-like field spec.auth.existingToken in v1"},
		// a list item or map value of a name or key and one other free string is a name and a value, whatever the value's called
		{"key and data", `{"type":"object","properties":{"params":{"type":"array","items":{"type":"object","properties":{"key":{"type":"string"},"data":{"type":"string"}}}}}}`,
			"unstructured, it takes a list of names and values at spec.params[] in v1"},
		{"name and val", `{"type":"object","properties":{"vars":{"type":"object","additionalProperties":{"type":"object","properties":{"name":{"type":"string"},"val":{"type":"string"}}}}}}`,
			"unstructured, it takes any key with a value at spec.vars.* in v1"},
		{"header name and value", `{"type":"object","properties":{"headers":{"type":"array","items":{"type":"object","properties":{"headerName":{"type":"string"},"headerValue":{"type":"string"},"required":{"type":"boolean"}}}}}}`,
			"unstructured, it takes a list of names and values at spec.headers[] in v1"},
		// documents and bytes
		{"file content", `{"type":"object","properties":{"files":{"type":"array","items":{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"mode":{"type":"integer"}}}}}}`,
			"unstructured, it takes a document at spec.files[].content in v1"},
		{"user data", `{"type":"object","properties":{"userData":{"type":"string"}}}`, "unstructured, it takes a document at spec.userData in v1"},
		{"script", `{"type":"object","properties":{"bootstrap":{"type":"object","properties":{"script":{"type":"string"}}}}}`, "unstructured, it takes a document at spec.bootstrap.script in v1"},
		{"cloud config", `{"type":"object","properties":{"cloudConfig":{"type":"string"}}}`, "unstructured, it takes a document at spec.cloudConfig in v1"},
		{"bytes", `{"type":"object","properties":{"ca":{"type":"string","format":"byte"}}}`, "unstructured, it takes encoded bytes at spec.ca in v1"},
		{"bytes in a list", `{"type":"object","properties":{"blobs":{"type":"array","items":{"type":"string","format":"byte"}}}}`, "unstructured, it takes encoded bytes at spec.blobs[] in v1"},
		// the words a schema names a credential by
		{"database url", `{"type":"object","properties":{"databaseUrl":{"type":"string"}}}`, "credential-like field spec.databaseUrl in v1"},
		{"webhook url", `{"type":"object","properties":{"alerts":{"type":"object","properties":{"webhookUrl":{"type":"string"}}}}}`, "credential-like field spec.alerts.webhookUrl in v1"},
		{"pass word", `{"type":"object","properties":{"passWord":{"type":"string"}}}`, "credential-like field spec.passWord in v1"},
		{"pass_word", `{"type":"object","properties":{"pass_word":{"type":"string"}}}`, "credential-like field spec.pass_word in v1"},
		{"pw", `{"type":"object","properties":{"pw":{"type":"string"}}}`, "credential-like field spec.pw in v1"},
		{"pem", `{"type":"object","properties":{"pem":{"type":"string"}}}`, "credential-like field spec.pem in v1"},
		{"key data", `{"type":"object","properties":{"keyData":{"type":"string"}}}`, "credential-like field spec.keyData in v1"},
		{"connection string run together", `{"type":"object","properties":{"connectionstring":{"type":"string"}}}`, "credential-like field spec.connectionstring in v1"},
		// a field named like a credential holds one only as a string, an int-or-string or a list of strings
		{"credential-named boolean", `{"type":"object","properties":{"acme":{"type":"object","properties":{"disableAccountKeyGeneration":{"type":"boolean"}}}}}`, ""},
		{"credential-named number", `{"type":"object","properties":{"sharedKey":{"type":"integer"},"tokenLimit":{"type":"number"}}}`, ""},
		{"credential-named enum", `{"type":"object","properties":{"auth":{"type":"string","enum":["None","Basic"]}}}`, ""},
		{"credential-named int or string", `{"type":"object","properties":{"apiKey":{"x-kubernetes-int-or-string":true}}}`, "credential-like field spec.apiKey in v1"},
		{"credential-named strings", `{"type":"object","properties":{"apiKeys":{"type":"array","items":{"type":"string"}}}}`, "credential-like field spec.apiKeys in v1"},
		// a quantity is no free string
		{"quantities", `{"type":"object","properties":{"limits":{"type":"object","additionalProperties":{"x-kubernetes-int-or-string":true,"anyOf":[{"type":"integer"},{"type":"string"}],
			"pattern":"` + strings.ReplaceAll(quantityPattern, `\`, `\\`) + `"}}}}`, ""},
		{"int or string map", `{"type":"object","properties":{"limits":{"type":"object","additionalProperties":{"x-kubernetes-int-or-string":true}}}}`,
			"unstructured, it takes any key with a string value at spec.limits in v1"},
		{"credential quantity", `{"type":"object","properties":{"tokens":{"x-kubernetes-int-or-string":true,"pattern":"` + strings.ReplaceAll(quantityPattern, `\`, `\\`) + `"}}}`, ""},
		// references and pointers that pass
		{"references", `{"type":"object","properties":{"issuerRef":{"type":"object","properties":{"group":{"type":"string"},"kind":{"type":"string"},"name":{"type":"string"}}},
			"parentRefs":{"type":"array","items":{"type":"object","properties":{"group":{"type":"string"},"kind":{"type":"string"},"name":{"type":"string"},"namespace":{"type":"string"},"port":{"type":"integer"}}}},
			"auth":{"type":"object","properties":{"existingSecret":{"type":"string"},"secretNames":{"type":"array","items":{"type":"string"}},"type":{"type":"string","enum":["basic"]}}},
			"redirect":{"type":"object","properties":{"path":{"type":"object","properties":{"type":{"type":"string","enum":["ReplaceFullPath"]},"replaceFullPath":{"type":"string"}}}}}}}`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := CheckCRD(crdJSON(t, c.spec), nil); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// check that every served version counts, one without a schema fails, and a version that isn't served doesn't
func TestCheckCRDVersions(t *testing.T) {
	crd := crdJSON(t, `{"type":"object","properties":{"sku":{"type":"string"}}}`)
	versions := crd["spec"].(map[string]any)["versions"].([]any)
	crd["spec"].(map[string]any)["versions"] = append(versions, map[string]any{"name": "v1beta1", "served": false})
	if got := CheckCRD(crd, nil); got != "" {
		t.Errorf("a version that isn't served counted: %s", got)
	}
	crd["spec"].(map[string]any)["versions"] = append(versions, map[string]any{"name": "v1beta1", "served": true})
	if got := CheckCRD(crd, nil); got != "unstructured, version v1beta1 has no schema" {
		t.Errorf("a served version without a schema gave %q", got)
	}
	bad := crdJSON(t, `{"type":"object","properties":{"password":{"type":"string"}}}`)
	crd["spec"].(map[string]any)["versions"] = append(versions, bad["spec"].(map[string]any)["versions"].([]any)[0])
	if got := CheckCRD(crd, nil); !strings.HasPrefix(got, ReasonCredential) {
		t.Errorf("a second served version's credential was missed: %q", got)
	}
	if got := CheckCRD(map[string]any{}, nil); got != "" {
		t.Errorf("a CRD with no versions gave %q", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
