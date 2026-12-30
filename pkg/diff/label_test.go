// tests that diff paths show a key or item name that looks like a secret as its stand-in, with made-up values

package diff

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// made-up values, the AWS documentation's example key and a random-looking token
const (
	awsExample = "AKIA" + "SHOPDEMO7KEY2345"
	randomName = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
)

// check that diff shows secret-looking keys and item names as numbered stand-ins, lined up by the keys themselves, while the steps keep the keys
func TestDiffSecretLookingKey(t *testing.T) {
	// two secret-looking keys in one map, and one more only side A has, in another map
	a := map[string]any{"data": map[string]any{randomName: "1", awsExample: "x", "mode": "a"}, "env": []any{map[string]any{"name": awsExample, "value": "1"}}}
	b := map[string]any{"data": map[string]any{randomName: "2", awsExample: "y", "mode": "b"}, "env": []any{map[string]any{"name": awsExample, "value": "2"}}}
	got := map[string]string{}
	for _, f := range Fields(a, b) {
		// checking the path shows no secret-looking name
		if strings.Contains(f.Path, randomName) || strings.Contains(f.Path, awsExample) {
			t.Errorf("diff path %q shows a secret-looking name", f.Path)
		}
		got[f.Path] = strings.Join(f.Keys, " ") + " = " + fmt.Sprint(f.A) + "/" + fmt.Sprint(f.B)
	}
	// checking each stand-in is paired by its key, AKIA sorts first so its redacted-key, with the values of that key on both sides
	want := map[string]string{
		`data["redacted-key"]`:    "f:data f:" + awsExample + " = x/y",
		`data["redacted-key-2"]`:  "f:data f:" + randomName + " = 1/2",
		"data.mode":               "f:data f:mode = a/b",
		"env[redacted-key].value": "f:env n:" + awsExample + " f:value = 1/2",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("diff fields = %v, want %v", got, want)
	}
}

// check that a stand-in on a field side B has reads the same in the diff as in the report steps, when a secret-looking key only side A has sorts before it
func TestDiffStandInMatchesReport(t *testing.T) {
	// AKIA sorts before the random name but only side A has it, in a map and in a named list
	a := map[string]any{"data": map[string]any{awsExample: "x", "mode": "a"}, "env": []any{map[string]any{"name": awsExample, "value": "1"}}}
	b := map[string]any{"data": map[string]any{randomName: "2", "mode": "b"}, "env": []any{map[string]any{"name": randomName, "value": "2"}}}
	got := map[string]string{}
	for _, f := range Fields(a, b) {
		// checking the path shows no secret-looking name
		if strings.Contains(f.Path, randomName) || strings.Contains(f.Path, awsExample) {
			t.Errorf("diff path %q shows a secret-looking name", f.Path)
		}
		got[f.Path] = fmt.Sprint(f.A) + "/" + fmt.Sprint(f.B)
		// checking a field side B has is shown with the stand-ins its report steps carry, invoking redact.ReportedKeys, its defined in pkg/redact/reported.go
		if f.B == nil {
			continue
		}
		for _, k := range redact.ReportedKeys(b, f.Keys) {
			if strings.Contains(k, "redacted-key") && !strings.Contains(f.Path, k[2:]+"]") && !strings.Contains(f.Path, k[2:]+`"]`) {
				t.Errorf("diff path %q, report step %q", f.Path, k)
			}
		}
	}
	// checking side B's keys are numbered among side B's keys, and side A's own come after them so no two rows look the same
	want := map[string]string{
		`data["redacted-key"]`:   "<nil>/2",
		`data["redacted-key-2"]`: "x/<nil>",
		"data.mode":              "a/b",
		"env[redacted-key]":      "<nil>/map[name:" + randomName + " value:2]",
		"env[redacted-key-2]":    "map[name:" + awsExample + " value:1]/<nil>",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("diff fields = %v, want %v", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
