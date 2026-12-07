// fuzzes ParseKeyTemplate and Execute against text/template itself

package text

import (
	"strings"
	"testing"
	"text/template"
)

// check that any template ParseKeyTemplate accepts gives the same key text/template gives
func FuzzKeyTemplate(f *testing.F) {
	// seeding with the default template, trim markers, a comment, a repeated field, an unknown field and a broken action
	for _, s := range []string{"{{.Cluster}}/{{.Namespace}}/{{.Name}}", "/p/{{ .Name -}} x", "{{/* c */}}{{.Name}}", "a{{.Name}}{{.Name}}", "{{.Nope}}", "{{"} {
		f.Add(s, "prod", "shop", "db")
	}
	f.Fuzz(func(t *testing.T, s, cluster, namespace, name string) {
		k, err := ParseKeyTemplate(s)
		// checking if the template was refused, if so theres no key to compare
		if err != nil {
			return
		}
		// parsing the same template with text/template, which should accept it too
		tmpl, err := template.New("key").Option("missingkey=error").Parse(s)
		if err != nil {
			t.Fatalf("%q: accepted here, refused by text/template: %v", s, err)
		}
		var b strings.Builder
		// checking if text/template fails to fill it in, a field missing from the map is an error
		if err := tmpl.Execute(&b, map[string]string{"Cluster": cluster, "Namespace": namespace, "Name": name}); err != nil {
			t.Fatalf("%q: accepted here, text/template fails: %v", s, err)
		}
		// checking if the two keys differ
		if got := k.Execute(cluster, namespace, name); got != b.String() {
			t.Fatalf("%q gives %q, text/template %q", s, got, b.String())
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
