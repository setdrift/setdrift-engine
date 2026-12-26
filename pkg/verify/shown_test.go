// tests that verify prints a changed field's values as the redactor leaves the whole object, not just the lone field

package verify

import (
	"encoding/json"
	"testing"

	sdiff "setdrift.io/setdrift-engine/pkg/diff"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// check the value after a secret-like flag in args is hidden, while a plain changed field keeps its values
func TestShownHidesFlagValue(t *testing.T) {
	var live, result map[string]any
	if err := json.Unmarshal([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","spec":{"replicas":2,"template":{"spec":{"containers":[{"name":"web","args":["--db-pass","hunter2xyz"]}]}}}}`), &live); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`{"apiVersion":"apps/v1","kind":"Deployment","spec":{"replicas":3,"template":{"spec":{"containers":[{"name":"web","args":["--db-pass","$(SETDRIFT_ARGS_1)"]}]}}}}`), &result); err != nil {
		t.Fatal(err)
	}
	// invoking shown, its defined in dryrun.go
	show := shown(live, result)
	fields := sdiff.Fields(applyComparable(live), applyComparable(result))
	if len(fields) != 2 {
		t.Fatalf("got %d fields, want replicas and the args item", len(fields))
	}
	for _, f := range fields {
		a, b := show.values(f)
		switch f.Path {
		case "spec.replicas":
			if a != f.A || b != f.B {
				t.Errorf("%s = %v, %v, want %v, %v", f.Path, a, b, f.A, f.B)
			}
		default:
			if a != redact.Placeholder {
				t.Errorf("%s cluster value = %v, want the placeholder", f.Path, a)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
