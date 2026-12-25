// tests the small parsing helpers of the package from the inside, plainKind and decodeManifests

package collect

import (
	"bytes"
	"testing"
)

// check that plainKind accepts kubernetes style kind names and refuses digits first, paths, spaces and non-ascii
func TestPlainKind(t *testing.T) {
	// checking each kind name against what plainKind should say
	for kind, want := range map[string]bool{"Pod": true, "V1Beta1Thing": true, "": false, "1Pod": false, "../x": false, "Pod Spec": false, "Pöd": false} {
		// checking if plainKind gives the expected answer
		if got := plainKind(kind); got != want {
			t.Errorf("plainKind(%q) = %v, want %v", kind, got, want)
		}
	}
}

// check that decodeManifests, which reads whatever a --from-dir directory holds, may fail but never panics
func FuzzDecodeManifests(f *testing.F) {
	// seeding the fuzzer with valid, empty and broken documents
	for _, s := range []string{"", "---\n", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n", "{\"kind\":\"List\",\"items\":[1]}", "- a\n", "kind: [\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, _, _ = decodeManifests(bytes.NewReader(b))
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
