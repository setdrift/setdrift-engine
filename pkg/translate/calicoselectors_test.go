// tests the label keys read from Calico's string selectors, for each operator, and from selectors that dont parse

package translate

import (
	"reflect"
	"testing"
)

// check that each Calico selector operator gives back the label keys it names, and a selector that doesnt parse gives back every word that could be one
func TestCalicoKeys(t *testing.T) {
	for _, c := range []struct {
		name, sel string
		want      []string
	}{
		{name: "empty, selects everything", sel: ""},
		{name: "all()", sel: "all()"},
		{name: "global()", sel: "global()"},
		{name: "==", sel: "app == 'web'", want: []string{"app"}},
		{name: "== with double quotes", sel: `ai.gke.io/model == "gemma"`, want: []string{"ai.gke.io/model"}},
		{name: "!=", sel: "tier != 'db'", want: []string{"tier"}},
		{name: "in", sel: "tier in {'a', 'b'}", want: []string{"tier"}},
		{name: "in an empty set", sel: "tier in {}", want: []string{"tier"}},
		{name: "not in", sel: "tier not in {'a','b'}", want: []string{"tier"}},
		{name: "has()", sel: "has(role)", want: []string{"role"}},
		{name: "!has()", sel: "!has(x)", want: []string{"x"}},
		{name: "contains", sel: "app contains 'we'", want: []string{"app"}},
		{name: "starts with", sel: "app starts with 'we'", want: []string{"app"}},
		{name: "ends with", sel: "app ends with 'eb'", want: []string{"app"}},
		{name: "&&", sel: "app == 'web' && tier in {'a','b'}", want: []string{"app", "tier"}},
		{name: "||", sel: "app == 'web' || has(canary)", want: []string{"app", "canary"}},
		{name: "! and parentheses", sel: "!(app == 'web' && (has(a) || b != 'c')) && all()", want: []string{"app", "a", "b"}},
		{name: "a key named like a keyword", sel: "in == 'x' && has(not)", want: []string{"in", "not"}},
		{name: "a value with operators in it", sel: "app == 'a && has(b)'", want: []string{"app"}},
		{name: "a Namespace's label through pcns.", sel: "pcns.team == 'pay'", want: []string{"team"}},
		{name: "a ServiceAccount's label through pcsa.", sel: "has(pcsa.role)", want: []string{"role"}},
		{name: "doesnt parse, a missing value", sel: "app == && has(tier)", want: []string{"app", "tier"}},
		{name: "doesnt parse, a quote left open", sel: "app == 'web && tier == 'db'", want: []string{"app", "db"}},
		{name: "doesnt parse, an unknown operator", sel: "app ~= 'web' || ai.gke.io/model like 'g'", want: []string{"app", "ai.gke.io/model", "like"}},
		{name: "doesnt parse, a character outside the syntax", sel: "app == 'web' ; tier == 'db'", want: []string{"app", "tier"}},
		{name: "doesnt parse, an unknown function", sel: "exists(app)", want: []string{"exists", "app"}},
		{name: "doesnt parse, a set without quotes", sel: "tier in {a, b}", want: []string{"tier", "a", "b"}},
	} {
		if got := calicoKeys(c.sel); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %q gave %q, want %q", c.name, c.sel, got, c.want)
		}
	}
}

// check that string selectors are read from every selector field of a Calico policy, and strings in other fields are not
func TestCalicoSelectorKeys(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{
		"selector":               "app == 'web'",
		"namespaceSelector":      "has(team)",
		"serviceAccountSelector": "role == 'api'",
		"order":                  "has(notakey)",
		"ingress": []any{map[string]any{"action": "Allow", "source": map[string]any{
			"selector": "tier in {'a'}", "notSelector": "canary == 'true'", "serviceAccounts": map[string]any{"selector": "pcsa.env == 'prod'"}}}},
	}}
	got := map[string]bool{}
	calicoSelectorKeys(obj, "", func(k string) { got[k] = true })
	want := map[string]bool{"app": true, "team": true, "role": true, "tier": true, "canary": true, "env": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
