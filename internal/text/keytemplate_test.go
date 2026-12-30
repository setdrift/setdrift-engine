// tests the remote secret key templates, what they fill in, what they refuse and which fields they use

package text

import (
	"strings"
	"testing"
)

// check that key templates fill in the cluster, namespace and name, with trim markers and comments handled like text/template
func TestKeyTemplate(t *testing.T) {
	for in, want := range map[string]string{
		"{{.Cluster}}/{{.Namespace}}/{{.Name}}": "prod/shop/db",
		"/prod/{{.Namespace}}/{{.Name}}":        "/prod/shop/db",
		"{{ .Name }}-{{- .Namespace -}} x":      "db-shopx",
		"plain":                                 "plain",
		"":                                      "",
		"{{/* a comment */}}{{.Name}}":          "db",
	} {
		k, err := ParseKeyTemplate(in)
		if err != nil {
			t.Errorf("%q: %v", in, err)
			continue
		}
		// checking if the key differs from the one expected
		if got := k.Execute("prod", "shop", "db"); got != want {
			t.Errorf("%q gives %q, want %q", in, got, want)
		}
	}
}

// check that anything but text and the known fields is refused with a message saying why
func TestKeyTemplateRefuses(t *testing.T) {
	for in, want := range map[string]string{
		"{{.Name":                           "unclosed action",
		"{{.Namespce}}/{{.Name}}":           "unknown field .Namespce",
		"{{.Name | printf \"%s\"}}":         "not defined",
		"{{printf \"%s\" .Name}}":           "function \"printf\" not defined",
		"{{if .Name}}x{{end}}":              "not supported",
		"{{$x := .Name}}{{$x}}":             "not supported",
		"{{.Name.Inner}}":                   "not supported",
		"{{define \"a\"}}x{{end}}{{.Name}}": "define and block",
		"{{.}}":                             "not supported",
	} {
		_, err := ParseKeyTemplate(in)
		// checking if the template was accepted, or refused with another message
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: error %v, want one containing %q", in, err, want)
		}
	}
}

// check a parse error never shows a credential the template holds
func TestKeyTemplateErrorHidesCredential(t *testing.T) {
	const token = "AKIA" + "Q3EGVNZLWPYTK4XD"
	for _, in := range []string{"{{ " + token + " }}", "{{ . | " + token + " }}", "{{ define \"" + token + "\" }}"} {
		if _, err := ParseKeyTemplate(in); err == nil || strings.Contains(err.Error(), token) {
			t.Errorf("%q gives %v", in, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
