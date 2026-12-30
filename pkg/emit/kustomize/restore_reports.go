// writes the identity report, what each ServiceAccount's cloud identity may do, as a reference template per identity in platform/<cloud>/identities/ and as sentences in the platform's playbook

package kustomize

import (
	"encoding/json"
	"path/filepath"

	"setdrift.io/setdrift-engine/pkg/capability"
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
	}{{capability.AWS, d.eksp}, {capability.Azure, d.aksp}, {capability.GCP, d.gkep}} {
		var rs []identity.Report
		// invoking identity.FromSnapshot for every identity's report, keeping this cloud's, its defined in pkg/identity/report.go
		for _, r := range identity.FromSnapshot(d.s) {
			// checking if the report is for this cloud, if so its kept
			if r.Cloud == c.cloud {
				rs = append(rs, r)
			}
		}
		// checking if this cloud has no reports or no playbook, if so the cloud is skipped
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
		// going through the reports, each gets its lines in the playbook and its template file
		for _, r := range rs {
			// invoking identity.Lines for the report as sentences, its defined in pkg/identity/words.go
			for _, l := range identity.Lines(r) {
				q.printf("- %s\n", l)
			}
			// writing the report as the identity's template, named by r.File
			b, err := json.MarshalIndent(r, "", "  ")
			if err != nil {
				return err
			}
			// invoking out.writeObject to write it as it is, translate reads it back and it holds no object's keys, its defined in kustomize.go
			if err := out.writeObject(filepath.Join(dir, r.File()), append(b, '\n')); err != nil {
				return err
			}
		}
		q.printf("\n")
	}
	return nil
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
