// checks that the chart renders only flags the built setdrift-gatekeeper defines, for every topology and destination, with cloud values off and on

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/internal/charttest"
)

// check that setdrift-gatekeeper parses every args list the chart renders for its container, and that none is a cloud flag it doesn't have
func TestChartArgsParse(t *testing.T) {
	keys := filepath.Join(t.TempDir(), "keys.json")
	if err := os.WriteFile(keys, []byte(`{"keys":[{"kty":"RSA","kid":"acme","n":"AQAB","e":"AQAB"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rendered := 0
	for _, c := range charttest.Cases(keys) {
		for _, args := range charttest.Args(t, c, "gatekeeper") {
			rendered++
			// invoking newFlags, its defined in main.go, so the set is the one the binary parses
			fs, _, _ := newFlags(&options{})
			if err := fs.Parse(args); err != nil {
				t.Errorf("%s: %v in %q", c.Name, err, args)
			} else if len(fs.Args()) > 0 {
				t.Errorf("%s: %q aren't flags", c.Name, fs.Args())
			}
			for _, a := range args {
				if strings.HasPrefix(a, "--cloud") {
					t.Errorf("%s: the chart renders %s", c.Name, a)
				}
			}
		}
	}
	if rendered == 0 {
		t.Fatal("the chart rendered no gatekeeper container")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
