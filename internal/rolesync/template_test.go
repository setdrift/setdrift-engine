// writes the chart's admission policy template from Policy and PolicyBinding, so the policy the chart installs and the one the syncer and agent check are one
// make golden rewrites it, and the test fails when the template and the code differ

package rolesync

import (
	"bytes"
	"flag"
	"os"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// update rewrites the chart's template instead of comparing against it, make golden sets it
var update = flag.Bool("update", false, "rewrite charts/setdrift-agent/templates/rolesync-policy.yaml from Policy")

// templatePath is the chart's policy template
const templatePath = "../../charts/setdrift-agent/templates/rolesync-policy.yaml"

// templateHeader opens the template, saying where it comes from
const templateHeader = `{{- /* written by internal/rolesync/template_test.go from Policy and PolicyBinding, run make golden after changing them; never edit it by hand */}}
{{- if include "setdrift-agent.syncRoles" . }}
# bounds the agent's two ClusterRoles, the bindings that name the agent or its role syncer, and everything the syncer writes
# the syncer won't write and the agent raises an RBAC_POLICY_MISSING finding while this policy or its binding is missing or changed
`

// templateFooter closes the template
const templateFooter = `{{- end }}

# Copyright The SetDrift Authors
# SPDX-License-Identifier: Apache-2.0
`

// chartTemplate gives back the template, the policy built with the chart's own template actions for the names
func chartTemplate(t *testing.T) []byte {
	t.Helper()
	// the names are tokens without spaces while the YAML is written, so a long line never folds inside a template action, then the actions go in
	n := Names{Release: "SETDRIFTRELEASE", Namespace: "SETDRIFTNAMESPACE"}
	actions := strings.NewReplacer("SETDRIFTRELEASE", "{{ include `setdrift-agent.name` . }}", "SETDRIFTNAMESPACE", "{{ .Release.Namespace }}")
	var b bytes.Buffer
	b.WriteString(templateHeader)
	for i, obj := range []any{Policy(n), PolicyBinding(n)} {
		y, err := yaml.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		s := strings.Replace(string(y), "  creationTimestamp: null\n", "", 1)
		s = strings.Replace(s, "status: {}\n", "", 1)
		s = actions.Replace(s)
		s = strings.Replace(s, "metadata:\n", "metadata:\n  labels:\n    {{- include \"setdrift-agent.labels\" . | nindent 4 }}\n", 1)
		if i > 0 {
			b.WriteString("---\n")
		}
		b.WriteString(s)
	}
	b.WriteString(templateFooter)
	return b.Bytes()
}

// check that the chart's template is what Policy and PolicyBinding build, run make golden after an intended change
func TestPolicyTemplate(t *testing.T) {
	want := chartTemplate(t)
	// checking if -update was given, if so the template is written from the code
	if *update {
		if err := os.WriteFile(templatePath, want, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(templatePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("%s isn't what Policy builds; run make golden and review the diff", templatePath)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
