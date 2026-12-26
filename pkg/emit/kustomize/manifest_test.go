// tests that checking a manifest finds the same parse errors as decoding it

package kustomize

import (
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that check keeps the error of gives back, and keeps none where of keeps none, without decoding the manifests that parse
func TestManifestsCheck(t *testing.T) {
	for _, manifest := range []string{`{"kind":"ConfigMap"}`, ` {"kind":"ConfigMap"} `, `null`, `[1]`, `"text"`, `{"kind":`, `{kind: ConfigMap}`, ``} {
		r := &snapshotv1alpha1.Resource{Kind: "ConfigMap", Namespace: "shop", Name: "settings", ManifestJson: manifest}
		var checked, decoded manifests
		checked.check(r)
		decoded.of(r)
		// checking if both keep the same error, or both none
		if (checked.err == nil) != (decoded.err == nil) || (checked.err != nil && checked.err.Error() != decoded.err.Error()) {
			t.Errorf("%q: check kept %v, of kept %v", manifest, checked.err, decoded.err)
		}
		// checking if a manifest that parses was kept decoded, check is there so it isnt
		if checked.err == nil && len(checked.decoded) > 0 {
			t.Errorf("%q: check kept the decoded manifest", manifest)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
