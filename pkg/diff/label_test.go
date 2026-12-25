// tests that diff paths show a key or item name that looks like a secret as its stand-in, with made-up values

package diff

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// made-up values, the AWS documentation's example key and a random-looking token
const (
	awsExample = "AKIAIOSFODNN7EXAMPLE"
	randomName = "Zq8xT2vLm9Rk4Wc7Np3Hb6Yd"
)

// check that diff shows a secret-looking key or item name as its stand-in, while its steps keep the key to find the field
func TestDiffSecretLookingKey(t *testing.T) {
	a := map[string]any{"data": map[string]any{randomName: "1", "mode": "a"}, "env": []any{map[string]any{"name": awsExample, "value": "1"}}}
	b := map[string]any{"data": map[string]any{randomName: "2", "mode": "b"}, "env": []any{map[string]any{"name": awsExample, "value": "2"}}}
	var shown []string
	for _, f := range Fields(a, b) {
		shown = append(shown, f.Path)
		// checking the path shows no secret-looking name
		if strings.Contains(f.Path, randomName) || strings.Contains(f.Path, awsExample) {
			t.Errorf("diff path %q shows a secret-looking name", f.Path)
		}
		// checking the steps still name the key, so ownership and reported values find the field
		if strings.Contains(f.Path, redact.Label(randomName)) && f.Keys[len(f.Keys)-1] != "f:"+randomName {
			t.Errorf("steps = %v", f.Keys)
		}
	}
	want := `data["` + redact.Label(randomName) + `"] data.mode env[` + redact.Label(awsExample) + "].value"
	if strings.Join(shown, " ") != want {
		t.Errorf("diff paths = %v, want %s", shown, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
