// fuzzes the snapshot readers with whatever file diff might be given

package snapshot

import "testing"

// check that Parse and UnmarshalInspectJSON take any file diff might be given, they may fail but never panic
func FuzzParse(f *testing.F) {
	// seeding the corpus with empty, protobuf and JSON inputs
	for _, s := range []string{"", "{}", "\x0a\x04test", "{\"cluster\":{\"name\":\"x\"}}", "[]", "null"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		// invoking Parse and UnmarshalInspectJSON on the input, theyre defined in snapshot.go
		_, _ = Parse(b)
		_, _ = UnmarshalInspectJSON(b)
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
