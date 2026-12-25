// tests that a ConstraintTemplate's kind and an admission policy's variable names are kept, while a credential in either is still redacted

package redact_test

import (
	"slices"
	"strings"
	"testing"
)

// awsKey is AWS's documented example access key, built here so secret scanners dont flag the file
const awsKey = "AKIA" + "IOSFODNN7EXAMPLE"

// check that a ConstraintTemplate's kind is kept when its the template's name in lower case, and judged as before otherwise
func TestConstraintTemplateKind(t *testing.T) {
	template := func(name, kind string) string {
		return `{"apiVersion": "templates.gatekeeper.sh/v1", "kind": "ConstraintTemplate", "metadata": {"name": "` + name + `"},
		  "spec": {"crd": {"spec": {"names": {"kind": "` + kind + `"}}},
		    "targets": [{"target": "admission.k8s.gatekeeper.sh", "rego": "package acme"}]}}`
	}
	for _, c := range []struct {
		name, manifest string
		want           []string
	}{
		// a kind like AKS's K8sAzureV2NoPrivilege, its words and digits run together read as random
		{"kind-is-name", template("k8sacmev3shopallowedregistries", "K8sAcmeV3ShopAllowedRegistries"), nil},
		{"random-kind", template("shop-policy", "Xq7Rz2Lm9Vb4Nc8Kd3Hf6Jt1Wp5Ys0Ga"), []string{"spec.crd.spec.names.kind"}},
		{"key-as-kind", template("akiaiosfodnn7example", awsKey), []string{"spec.crd.spec.names.kind"}},
	} {
		o := process(t, c.manifest)
		// checking if exactly the expected fields were redacted
		if got := paths(o); !slices.Equal(got, c.want) {
			t.Errorf("%s: redacted %v, want %v", c.name, got, c.want)
		}
	}
}

// check that an admission policy's variable names are kept when theyre CEL identifiers, and a credential or a value that isnt one is still redacted
func TestPolicyVariableNames(t *testing.T) {
	policy := func(kind, name string) string {
		return `{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "` + kind + `", "metadata": {"name": "shop-audience"},
		  "spec": {"variables": [{"name": "` + name + `", "expression": "has(object.spec)"}],
		    "validations": [{"expression": "variables.` + name + ` == true"}]}}`
	}
	for _, c := range []struct {
		name, manifest string
		want           []string
	}{
		// a name like GKE's oldPodHasNodeP4SAAudience, mixed case with a digit reads as random
		{"validating", policy("ValidatingAdmissionPolicy", "oldPodHasNodeP7SAAudience"), nil},
		{"mutating", policy("MutatingAdmissionPolicy", "newPodHasShopV2SAAudience"), nil},
		// the key is caught in the expression that uses it too, and its item is labelled by its index so no path shows it
		{"key-as-name", policy("ValidatingAdmissionPolicy", awsKey),
			[]string{"spec.validations[0].expression", "spec.variables[0].name"}},
		{"key-as-mutating-name", policy("MutatingAdmissionPolicy", awsKey),
			[]string{"spec.validations[0].expression", "spec.variables[0].name"}},
		// a short ordinary name is kept and labels its item
		{"short-name", policy("ValidatingAdmissionPolicy", "isShop"), nil},
	} {
		o := process(t, c.manifest)
		// checking if exactly the expected fields were redacted
		if got := paths(o); !slices.Equal(got, c.want) {
			t.Errorf("%s: redacted %v, want %v", c.name, got, c.want)
		}
		// checking the key reaches no redaction path or finding
		shown := strings.Join(paths(o), " ")
		for _, f := range o.Findings {
			shown += " " + f.GetMessage()
		}
		if strings.Contains(shown, awsKey) {
			t.Errorf("%s: key shown in %s", c.name, shown)
		}
	}
	// an ordinary name that reads as random still labels its item, so a key in its expression is found under it
	o := process(t, `{"apiVersion": "admissionregistration.k8s.io/v1", "kind": "ValidatingAdmissionPolicy", "metadata": {"name": "shop-audience"},
	  "spec": {"variables": [{"name": "oldPodHasNodeP7SAAudience", "expression": "'`+awsKey+`'"}]}}`)
	if got := paths(o); !slices.Equal(got, []string{"spec.variables[oldPodHasNodeP7SAAudience].expression"}) {
		t.Errorf("key in expression: redacted %v", got)
	}
	// a token outside spec.variables, in a custom resource's list of names, is judged as before
	o = process(t, `{"apiVersion": "shop.acme.io/v1", "kind": "Shop", "metadata": {"name": "shop", "namespace": "shop"},
	  "spec": {"items": [{"name": "Xq7Rz2Lm9Vb4Nc8Kd3Hf6Jt1Wp5Ys0Ga"}]}}`)
	if got := paths(o); len(got) != 1 {
		t.Errorf("random name in spec.items: redacted %v, want one", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
