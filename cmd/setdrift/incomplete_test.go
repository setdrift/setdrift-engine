// checks every finding that means the export is incomplete, and every warning, reaches the terminal and README.md, and that an incomplete export exits 3
// the chaos hunt found LIST_FAILED, dropped objects and unread versions only in the snapshot, with exit 0 and a summary that read like a full export

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/emit/kustomize"
	"setdrift.io/setdrift-engine/pkg/finding"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// findingSnapshot takes codes and gives back a snapshot with one finding of each about the read, and one on a ConfigMap, with the code in its message
func findingSnapshot(codes []string) *snapshotv1alpha1.Snapshot {
	cm := &snapshotv1alpha1.Resource{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "settings",
		ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"settings","namespace":"shop"}}`}
	s := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}, Resources: []*snapshotv1alpha1.Resource{cm}}
	// adding each code twice, about the read and on the ConfigMap
	for _, c := range codes {
		s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{Code: c, Message: "read " + strings.ToLower(c)})
		cm.Findings = append(cm.Findings, &snapshotv1alpha1.Finding{Code: c, Message: "on " + strings.ToLower(c)})
	}
	return s
}

// check that each Incomplete and Warning code is printed and in README.md, so no code of those classes is left in the snapshot alone
func TestIncompleteAndWarningsShown(t *testing.T) {
	for _, class := range []finding.Class{finding.Incomplete, finding.Warning} {
		// one code at a time, so the summary's cap on lines doesnt hide any
		for _, code := range finding.Codes(class) {
			s := findingSnapshot([]string{code})
			var out bytes.Buffer
			// invoking printSummary, its defined in summary.go
			printSummary(&out, s, "out", false, false)
			dir := t.TempDir()
			// invoking Emit to write the export with its README.md, its defined in pkg/emit/kustomize/kustomize.go
			if err := (kustomize.Emitter{}).Emit(s, dir); err != nil {
				t.Fatal(err)
			}
			readme, err := os.ReadFile(filepath.Join(dir, "clusters", "prod", "README.md"))
			if err != nil {
				t.Fatal(err)
			}
			// checking both findings are in the summary and README.md, the README reflows long lines, so its read as one line
			flat := strings.Join(strings.Fields(string(readme)), " ")
			for _, want := range []string{"Read " + strings.ToLower(code), "ConfigMap shop/settings: on " + strings.ToLower(code)} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("%s (%v): the summary lacks %q:\n%s", code, class, want, out.String())
				}
				if !strings.Contains(strings.ToLower(flat), strings.ToLower(want)) {
					t.Errorf("%s (%v): README.md lacks %q:\n%s", code, class, want, readme)
				}
			}
			// checking the heading says which it is, and the exit status follows
			heading := map[finding.Class]string{finding.Incomplete: "Incomplete: SetDrift couldn't read everything", finding.Warning: "Warnings:"}[class]
			if !strings.Contains(out.String(), heading) {
				t.Errorf("%s: the summary lacks %q", code, heading)
			}
			if class == finding.Incomplete && !strings.Contains(string(readme), "## Incomplete export") {
				t.Errorf("%s: README.md has no Incomplete export section", code)
			}
			err = (&exportOptions{}).incompleteError(s)
			var ee *exitError
			if got := errors.As(err, &ee) && ee.code == incompleteStatus; got != (class == finding.Incomplete) {
				t.Errorf("%s (%v): incompleteError = %v", code, class, err)
			}
		}
	}
}

// check that --allow-incomplete exits 0, and that a complete export says nothing about it
func TestAllowIncomplete(t *testing.T) {
	s := findingSnapshot([]string{"LIST_FAILED"})
	// checking the error names the count and the flag
	err := (&exportOptions{}).incompleteError(s)
	if err == nil || !strings.Contains(err.Error(), "2 findings") || !strings.Contains(err.Error(), "--allow-incomplete") {
		t.Errorf("incompleteError = %v", err)
	}
	if err := (&exportOptions{allowIncomplete: true}).incompleteError(s); err != nil {
		t.Errorf("with --allow-incomplete: %v", err)
	}
	// checking a snapshot with only quiet findings is complete, and prints no incomplete or warnings heading
	quiet := findingSnapshot([]string{"GENERATED_SKIPPED"})
	if err := (&exportOptions{}).incompleteError(quiet); err != nil {
		t.Errorf("quiet finding: %v", err)
	}
	var out bytes.Buffer
	printSummary(&out, quiet, "out", false, false)
	if strings.Contains(out.String(), "Incomplete") || strings.Contains(out.String(), "Warnings:") {
		t.Errorf("quiet finding shown:\n%s", out.String())
	}
}

// check that a from-dir export, which reads every file, exits 0 with no flag, the exit status changes only for what wasnt read
func TestCompleteExportExitsZero(t *testing.T) {
	if err := exportProd(t, "-o", filepath.Join(t.TempDir(), "out")); err != nil {
		t.Fatal(err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
