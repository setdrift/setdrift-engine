// writes the identity report, what each ServiceAccount's cloud identity may do, as a reference template per identity in platform/<cloud>/identities/ and in plain words in the platform's playbook

package kustomize

import (
	"encoding/json"
	"path/filepath"

	"setdrift.io/setdrift-engine/pkg/identity"
)

// identitiesDir is where each cloud's identity templates go, under platform/<cloud>/
const identitiesDir = "identities"

// identityReports writes each identity's report beside its cloud's platform set, and says in that platform's playbook what each may do
// SetDrift assigns no IAM, the templates are for people to read and apply, and translate reads them for the target's equivalents
func (d *restoreData) identityReports(out *outDir) error {
	// going through the clouds, each with its playbook
	for _, c := range []struct {
		cloud string
		q     *playbook
	}{{identity.AWS, d.eksp}, {identity.Azure, d.aksp}, {identity.GCP, d.gkep}} {
		var rs []identity.Report
		for _, r := range identity.FromSnapshot(d.s) {
			if r.Cloud == c.cloud {
				rs = append(rs, r)
			}
		}
		// checking if theres anything to say, and a playbook to say it in
		if len(rs) == 0 || c.q == nil {
			continue
		}
		dir := filepath.Join("platform", c.cloud, identitiesDir)
		q := c.q
		q.section("What each identity can do")
		q.printf("What each service account's cloud identity may do, read with `--cloud`, so\n"+
			"the new cluster's identities can be given the same. Each is also in\n"+
			"`%s/` as a reference template with the exact statements. SetDrift assigns no\n"+
			"IAM. Permissions set on a resource itself, like a bucket policy, aren't read.\n\n", filepath.ToSlash(dir))
		for _, r := range rs {
			for _, l := range identity.Lines(r) {
				q.printf("- %s\n", l)
			}
			b, err := json.MarshalIndent(r, "", "  ")
			if err != nil {
				return err
			}
			if err := out.write(filepath.Join(dir, r.File()), append(b, '\n')); err != nil {
				return err
			}
		}
		q.printf("\n")
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
