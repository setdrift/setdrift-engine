// keeps fields that are names by their API's own rules, whose text the object already shows unredacted, so redacting them hides nothing
// a Gatekeeper ConstraintTemplate's kind is its metadata.name in lower case, Gatekeeper refuses one where it isnt
// an admission policy's variable name is a CEL identifier and labels its list item, so every redaction and finding path shows it
// the credential patterns still run on both, a name holding one is judged like any value

package redact

import (
	"setdrift.io/setdrift-engine/internal/workcount"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"setdrift.io/setdrift-engine/pkg/resource"
)

var (
	// celIdentifier matches a CEL identifier, the API server refuses a policy variable name of any other shape
	celIdentifier = workcount.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// policyVariable matches the path of an item in an admission policy's spec.variables, labelled by its name as walk labels list items
	policyVariable = workcount.MustCompile(`^spec\.variables\[([^\]]*)\]$`)
)

// variableName takes the path of a map and a key and value in it and tells if the value is the name of an admission policy variable
// it counts only when the path labels the item by this same name, so its text is in every path under it whatever the redactor does
func variableName(path, key, s string) bool {
	m := policyVariable.FindStringSubmatch(path)
	return key == "name" && m != nil && m[1] == s && celIdentifier.MatchString(s) && matchValue(s) == ""
}

// variableItem takes the path of a list and an item's name and tells if its an admission policy variable named by a CEL identifier with no credential pattern
// such a name labels its item in the path, even when it reads as random, so variableName keeps it, a name that isnt one is labelled by its index
func variableItem(path, name string) bool {
	return strings.HasSuffix(path, "spec.variables") && policyVariable.MatchString(path+"["+name+"]") && celIdentifier.MatchString(name) && matchValue(name) == ""
}

// holdName takes an object and takes out a Gatekeeper ConstraintTemplate's kind, before the walk judges its fields
// it gives back a function that puts it back as it was, called once the walk is done
func holdName(o *resource.Object) func() {
	gvk := o.GroupVersionKind()
	// checking if its a ConstraintTemplate, the only kind with such a name outside a list
	if gvk.Group != "templates.gatekeeper.sh" || gvk.Kind != "ConstraintTemplate" {
		return func() {}
	}
	names, _, _ := unstructured.NestedFieldNoCopy(o.Object, "spec", "crd", "spec", "names")
	m, _ := names.(map[string]any)
	kind, _ := m["kind"].(string)
	// checking if the kind is the template's own name in lower case, which isnt redacted, and holds no credential pattern, matchValue is defined in patterns.go
	if kind == "" || strings.ToLower(kind) != o.GetName() || matchValue(kind) != "" {
		return func() {}
	}
	delete(m, "kind")
	return func() { m["kind"] = kind }
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
