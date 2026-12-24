// tests that a Role's or ClusterRole's rules compare as a set, so one rule or API group added is one field

package diff

import (
	"encoding/json"
	"reflect"
	"testing"
)

// role gives back a ClusterRole manifest with the given rules, as diff reads manifests
func role(t *testing.T, rules string) any {
	t.Helper()
	var m any
	if err := json.Unmarshal([]byte(`{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"setdrift-agent"},"rules":`+rules+`}`), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// one rule added among others is one added field, not every later rule shifted by one
func TestRulesInsertIsOneField(t *testing.T) {
	a := role(t, `[{"apiGroups":[""],"resources":["pods"],"verbs":["get","list"]},
		{"apiGroups":["actions.github.com"],"resources":["runners"],"verbs":["get","list"]},
		{"apiGroups":["apps"],"resources":["deployments"],"verbs":["get","list"]}]`)
	b := role(t, `[{"apiGroups":[""],"resources":["pods"],"verbs":["get","list"]},
		{"apiGroups":["acn.azure.com"],"resources":["nodenetworkconfigs"],"verbs":["get","list"]},
		{"apiGroups":["actions.github.com"],"resources":["runners"],"verbs":["get","list"]},
		{"apiGroups":["apps"],"resources":["deployments"],"verbs":["list","get"]}]`)
	got := Fields(a, b)
	// checking if the new rule is the only field, added whole at its index
	if len(got) != 1 || got[0].Path != "rules[1]" || got[0].A != nil || got[0].B == nil {
		t.Fatalf("fields %+v, want one added rule at rules[1]", got)
	}
	// checking if its steps lead to the added rule on the second side
	if v, ok := at(b, got[0].Keys); !ok || !reflect.DeepEqual(v, got[0].B) {
		t.Errorf("keys %v lead to %v", got[0].Keys, v)
	}
}

// a rule that gains an API group is one added string, and rules or verbs in another order are no difference
func TestRulesGrowByOneValue(t *testing.T) {
	a := role(t, `[{"apiGroups":["apps"],"resources":["deployments","statefulsets"],"verbs":["get"]},
		{"apiGroups":[""],"resources":["pods"],"verbs":["get","list","watch"]}]`)
	b := role(t, `[{"apiGroups":[""],"resources":["pods"],"verbs":["watch","list","get"]},
		{"apiGroups":["apps","extensions"],"resources":["statefulsets","deployments"],"verbs":["get"]}]`)
	got := Fields(a, b)
	want := []Field{{Path: "rules[1].apiGroups[extensions]", B: "extensions", Keys: []string{"f:rules", "i:1", "f:apiGroups", `v:"extensions"`}}}
	// checking if the one added API group is the only difference
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fields %+v, want %+v", got, want)
	}
	// checking if the steps read the added value on the second side
	if v, ok := at(b, got[0].Keys); !ok || v != "extensions" {
		t.Errorf("keys lead to %v, %v", v, ok)
	}
	// checking if the same rules in another order are identical
	if f := Fields(a, role(t, `[{"apiGroups":[""],"resources":["pods"],"verbs":["list","get","watch"]},
		{"apiGroups":["apps"],"resources":["statefulsets","deployments"],"verbs":["get"]}]`)); len(f) != 0 {
		t.Errorf("reordered rules differ: %+v", f)
	}
}

// a removed rule is removed whole, and a list outside a Role still compares by index, where order can matter
func TestRulesRemoveAndOtherLists(t *testing.T) {
	a := role(t, `[{"apiGroups":[""],"resources":["pods"],"verbs":["get"]},{"apiGroups":["batch"],"resources":["jobs"],"verbs":["get"]}]`)
	b := role(t, `[{"apiGroups":["batch"],"resources":["jobs"],"verbs":["get"]}]`)
	got := Fields(a, b)
	// checking if the removed rule is the only field, at its first side index
	if len(got) != 1 || got[0].Path != "rules[0]" || got[0].A == nil || got[0].B != nil {
		t.Fatalf("fields %+v, want one removed rule at rules[0]", got)
	}
	var x, y any
	_ = json.Unmarshal([]byte(`{"kind":"ConfigMap","rules":["a","b"]}`), &x)
	_ = json.Unmarshal([]byte(`{"kind":"ConfigMap","rules":["b","a"]}`), &y)
	// checking if another kind's list in another order still differs
	if f := Fields(x, y); len(f) != 2 {
		t.Errorf("a ConfigMap's reordered list gave %+v", f)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
