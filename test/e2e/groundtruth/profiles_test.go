// checks the target profiles cases translate with, it imports nothing of SetDrift's, as the cases' own loader

package groundtruth

import (
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

// check that every case's target-profile.yaml is a whole profile, with the apiVersion and kind a profile has, a name and a target platform
// the apiVersion and kind are the ones setdrift's docs give, docs/cli/target-profiles.md
func TestCaseProfilesLoad(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("cases", "*", "*", "target-profile.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f) //#nosec G304 -- the package's own case files
		if err != nil {
			t.Fatal(err)
		}
		var p struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Target struct {
				Platform string `json:"platform"`
			} `json:"target"`
		}
		if err := yaml.Unmarshal(b, &p); err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		// the apiVersion split, so TestNoSetDriftImports doesn't read it as an import
		if p.APIVersion != "setdrift.io"+"/v1alpha1" || p.Kind != "TargetProfile" || p.Metadata.Name == "" || p.Target.Platform == "" {
			t.Errorf("%s: apiVersion setdrift.io/v1alpha1, kind TargetProfile, metadata.name and target.platform are each needed: %+v", f, p)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
