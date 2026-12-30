// tests that Holds finds every case's values in the object as it is, so a test that finds none in what the redactor gave back knows theyre gone

package leakfixture

import (
	"encoding/json"
	"testing"
)

// check that every value of every case is found in its object before any redaction, under whatever encoding the case put it
func TestHoldsFindsEveryValue(t *testing.T) {
	for _, c := range Cases() {
		b, err := json.Marshal(c.Object)
		if err != nil {
			t.Fatal(err)
		}
		if got := Holds(string(b), c.Values); len(got) != len(c.Values) {
			t.Errorf("%s: found %d of its %d values", c, len(got), len(c.Values))
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
