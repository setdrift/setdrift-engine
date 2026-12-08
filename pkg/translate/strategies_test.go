// tests that every strategy the capability map names has an implementation in translate

package translate

import (
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
)

// check that every strategy the capability map takes has an implementation here, so a platform or cloud naming one always gets it
// a new strategy name in capability.StrategyNames fails this test until translate implements it
func TestStrategiesImplemented(t *testing.T) {
	// each strategy kind with the check that its name is implemented, the tables are in strategies.go
	implemented := map[string]func(string) bool{
		"identity.federation": func(s string) bool {
			// projected-token is injectFederation's, credential-file has the user write the file, from RESTORE.md's trust step
			return s == capability.ProjectedToken || s == capability.CredentialFile
		},
		"identity.trust":          func(s string) bool { return trusts[s] != nil },
		"secretManager.format":    func(s string) bool { return secretFormats[s] != nil },
		"buckets":                 func(s string) bool { return bucketWriters[s] != nil },
		"translate.images":        func(s string) bool { return imageCopies[s] != nil },
		"translate.createCommand": func(s string) bool { return createCommands[s] != nil },
	}
	// going through each kind of strategy the map takes
	for kind, names := range capability.StrategyNames() {
		has, ok := implemented[kind]
		// checking if the kind has no check here
		if !ok {
			t.Errorf("strategy kind %s has no check here: add it, with the table translate implements it in", kind)
			continue
		}
		// going through each name of the kind
		for _, n := range names {
			// checking if the name isnt none and isnt implemented
			if n != capability.None && !has(n) {
				t.Errorf("%s %q: the capability map takes it, and translate doesn't implement it", kind, n)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
