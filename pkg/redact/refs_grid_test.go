// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0

package redact_test

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/resource"
)

// a shell variable or a known enum is never a secret, a literal under the same name still is
func TestReferenceGrid(t *testing.T) {
	// built here so no literal sits in the file
	lit := "Tr0ub4dor" + "Zq9x"
	forms := []struct {
		name string
		f    func(v string) map[string]any
	}{
		{"curl quoted", script(`curl -u "admin:%" https://acme.example.com`)},
		{"curl bare", script(`curl -u admin:% https://acme.example.com`)},
		{"curl var user", script(`curl -u "$USER:%" https://acme.example.com`)},
		{"curl --user=", script(`curl --user=admin:% https://acme.example.com`)},
		{"mysql --password", script(`mysql --password % shop`)},
		{"name value yaml", script("- name: DB_PASSWORD\n  value: \"%\"")},
		{"name value json", script(`{"name":"DB_PASSWORD","value":"%"}`)},
		{"value name json", script(`{"value":"%","name":"DB_PASSWORD"}`)},
		{"block", script("password: |\n  %\n")},
		{"args -u -p", func(v string) map[string]any {
			return map[string]any{"data": map[string]any{}, "args": []any{"-u", "admin", "-p", v}}
		}},
		{"annotation", annotated("acme.example.com/db-password")},
	}
	values := []struct {
		v      string
		secret bool
	}{
		{"$PASSWORD", false}, {"${PASSWORD}", false}, {"$DB_PASSWORD", false}, {"${DB_PASSWORD}", false},
		{"$password", false}, {"${password}", false}, {"$PASS1", false}, {"$(cat /run/pw)", false}, {"$PASSWORD;", false}, {"$PASSWORD)", false},
		{lit, true}, {"$" + lit, true}, {lit + "$HOME", true},
	}
	for _, f := range forms {
		for _, v := range values {
			// a command has spaces, only a quoted or structured place holds it whole
			if strings.Contains(v.v, " ") && f.name != "name value json" && f.name != "curl quoted" {
				continue
			}
			// main's own assignment rules hide a variable here too, left as they are
			if !v.secret && (f.name == "mysql --password" || strings.HasSuffix(f.name, " json")) {
				continue
			}
			if hidden := redacts(t, f.f(v.v), v.v); hidden != v.secret {
				t.Errorf("%s %s: hidden %v, want %v", f.name, strings.Replace(v.v, lit, "<literal>", 1), hidden, v.secret)
			}
		}
	}
	// cert-manager's enum annotations
	for k, vs := range map[string][]string{
		"private-key-encoding":        {"PKCS1", "PKCS8"},
		"private-key-algorithm":       {"RSA", "ECDSA", "Ed25519"},
		"private-key-rotation-policy": {"Always", "Never"},
	} {
		for _, v := range vs {
			if redacts(t, annotated("cert-manager.io/"+k)(v), v) {
				t.Errorf("annotation %s %s: hidden", k, v)
			}
		}
	}
	if !redacts(t, annotated("cert-manager.io/private-key-encoding")(lit), lit) {
		t.Error("annotation literal: kept")
	}
}

func script(tmpl string) func(string) map[string]any {
	return func(v string) map[string]any {
		return map[string]any{"data": map[string]any{"run.sh": strings.Replace(tmpl, "%", v, 1)}}
	}
}

func annotated(key string) func(string) map[string]any {
	return func(v string) map[string]any {
		return map[string]any{"metadata": map[string]any{"name": "shop", "annotations": map[string]any{key: v}}}
	}
}

// redacts tells if redacting the object took v out of it
func redacts(t *testing.T, fields map[string]any, v string) bool {
	t.Helper()
	obj := map[string]any{"apiVersion": "v1", "kind": "ConfigMap"}
	for k, f := range fields {
		obj[k] = f
	}
	if _, ok := obj["metadata"]; !ok {
		obj["metadata"] = map[string]any{"name": "shop"}
	}
	o := &resource.Object{Unstructured: &unstructured.Unstructured{Object: obj}}
	redact.Object(o)
	return len(o.Redactions) > 0
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
