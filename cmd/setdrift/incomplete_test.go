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
			// the summary has finding.Safe's wording too, the same as README.md
			for _, want := range []string{finding.Safe(code, "read "+strings.ToLower(code)), "ConfigMap shop/settings: " + finding.Safe(code, "on "+strings.ToLower(code))} {
				if !strings.Contains(strings.ToLower(out.String()), strings.ToLower(want)) {
					t.Errorf("%s (%v): the summary lacks %q:\n%s", code, class, want, out.String())
				}
			}
			// README.md has the message, or for one ending with a cluster's error, finding.Safe's wording without it
			for _, msg := range []string{"read " + strings.ToLower(code), "on " + strings.ToLower(code)} {
				if want := finding.Safe(code, msg); !strings.Contains(strings.ToLower(flat), strings.ToLower(want)) {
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

// check that a conversion webhook's error, which can quote the object it was sent, never reaches README.md or the terminal, both have finding.Safe's wording
func TestErrorTextKeptOutOfReadme(t *testing.T) {
	// a fake token, put together so no scanner reads it as a real one
	token := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6Q7r8"
	s := findingSnapshot(nil)
	s.Findings = append(s.Findings,
		&snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: `acme.io/v1, Resource=widgets: conversion webhook for acme.io/v1, Kind=Widget failed: spec.apiToken "` + token + `" is invalid`},
		&snapshotv1alpha1.Finding{Code: "LIST_STORAGE_VERSION", Message: "widgets.acme.io: read at v1alpha1, the version its CustomResourceDefinition stores, which needs no conversion, and the export writes it at v1alpha1, as reading it at its preferred version v1 failed: conversion webhook said token=" + token})
	var out bytes.Buffer
	printSummary(&out, s, "out", false, false)
	dir := t.TempDir()
	if err := (kustomize.Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(dir, "clusters", "prod", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	flat := strings.Join(strings.Fields(string(readme)), " ")
	// checking README.md has the type and the reason class, and none of the error's text
	for _, want := range []string{"acme.io/v1, Resource=widgets couldn't be listed (webhook failed) (LIST_FAILED)", "widgets.acme.io was read at the version its CustomResourceDefinition stores"} {
		if !strings.Contains(flat, want) {
			t.Errorf("README.md lacks %q:\n%s", want, readme)
		}
	}
	for _, leak := range []string{token, "apiToken", "is invalid"} {
		if strings.Contains(string(readme), leak) {
			t.Errorf("README.md has %q from the error:\n%s", leak, readme)
		}
	}
	// checking the terminal shows the same wording, without the error's text
	for _, leak := range []string{token, "apiToken", "is invalid"} {
		if strings.Contains(out.String(), leak) || !strings.Contains(out.String(), "acme.io/v1, Resource=widgets couldn't be listed (webhook failed) (LIST_FAILED)") {
			t.Errorf("summary has %q or lacks the wording:\n%s", leak, out.String())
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

// check that a read the cluster refused only Secrets to, as a view-only role does, exits 0 with the note in the summary, README.md and RESTORE.md
// and RESTORE.md lists the Secrets the workloads name, names and keys only, while Secrets with another refused type still exit 3
func TestSecretsOnlyRefusedComplete(t *testing.T) {
	note := "Secrets weren't listed (the cluster's role refuses it, as view-only roles like AmazonEKSViewPolicy do)"
	s := findingSnapshot(nil)
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{Code: "SECRETS_NOT_LISTED", Message: note})
	s.Scope = &snapshotv1alpha1.ReadScope{Unread: []*snapshotv1alpha1.Unread{{Kind: "Secret", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}}
	s.Inventory = &snapshotv1alpha1.Inventory{SecretReferences: []*snapshotv1alpha1.SecretReference{
		{Namespace: "shop", Name: "db", Keys: []string{"password"}, ReferencedBy: []string{"Deployment shop/web"}},
		{Namespace: "shop", Name: "api-keys", AllKeys: true, ReferencedBy: []string{"Deployment shop/web"}},
	}}
	if err := (&exportOptions{}).incompleteError(s); err != nil {
		t.Errorf("Secrets alone refused: %v, want exit 0", err)
	}
	var out bytes.Buffer
	printSummary(&out, s, "out", false, false)
	if !strings.Contains(out.String(), note) || strings.Contains(out.String(), "Incomplete") {
		t.Errorf("summary:\n%s", out.String())
	}
	dir := t.TempDir()
	if err := (kustomize.Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, "clusters", "prod", name))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	if readme := read("README.md"); !strings.Contains(readme, note) || strings.Contains(readme, "## Incomplete export") {
		t.Errorf("README.md:\n%s", readme)
	}
	restore := read("RESTORE.md")
	for _, want := range []string{note, "| `shop/db` | `password` | Deployment shop/web |", "| `shop/api-keys` | every key | Deployment shop/web |"} {
		if !strings.Contains(restore, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, restore)
		}
	}
	// checking Secrets with another refused type are still incomplete
	s.Findings = append(s.Findings, &snapshotv1alpha1.Finding{Code: "LIST_FAILED", Message: "/v1, Resource=configmaps: configmaps is forbidden"})
	err := (&exportOptions{}).incompleteError(s)
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != incompleteStatus {
		t.Errorf("Secrets and ConfigMaps refused: %v, want exit 3", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
