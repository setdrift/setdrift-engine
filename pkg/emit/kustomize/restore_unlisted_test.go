// tests RESTORE.md's table of the Secrets to make again when the cluster refused Secrets, from the Secrets the exported objects name

package kustomize

import (
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// unlistedRestore exports a snapshot whose read refused Secrets where unread says, with the references given, and gives back RESTORE.md
func unlistedRestore(t *testing.T, note string, unread []*snapshotv1alpha1.Unread, refs ...*snapshotv1alpha1.SecretReference) string {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "shop"},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{configMap("shop", "settings", "")},
		Findings:  []*snapshotv1alpha1.Finding{{Code: "SECRETS_NOT_LISTED", Message: note}},
		Scope:     &snapshotv1alpha1.ReadScope{Unread: unread},
		Inventory: &snapshotv1alpha1.Inventory{SecretReferences: refs},
	}
	dir := t.TempDir()
	if err := (Emitter{SourceContext: "shop-ctx"}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	return readFile(t, ClusterDir(dir, "shop"), "RESTORE.md")
}

// check the table lists only the namespaces whose Secrets werent read, marks the ones a controller fills in, escapes a key, shows a redacted name as such, and says what it leaves out
func TestRestoreUnlistedSecrets(t *testing.T) {
	refs := []*snapshotv1alpha1.SecretReference{
		{Namespace: "kube-system", Name: "cloud-creds", Keys: []string{"a|b"}, ReferencedBy: []string{"apps/Deployment kube-system/csi"}},
		{Namespace: "kube-system", Name: "edge-tls", Keys: []string{"tls.crt"}, FilledBy: "cert-manager", ReferencedBy: []string{"cert-manager.io/Certificate kube-system/edge"}},
		{Namespace: "kube-system", Name: redact.Placeholder, AllKeys: true, ReferencedBy: []string{"Pod kube-system/x"}},
		{Namespace: "shop", Name: "db", Keys: []string{"password"}, ReferencedBy: []string{"apps/Deployment shop/web"}},
	}
	got := unlistedRestore(t, "Secrets weren't listed in 1 namespace: kube-system (the cluster's role refuses it)",
		[]*snapshotv1alpha1.Unread{{Namespace: "kube-system", Kind: "Secret", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}, refs...)
	flat := strings.Join(strings.Fields(got), " ")
	for _, want := range []string{
		"| `kube-system/cloud-creds` | `a\\|b` | apps/Deployment kube-system/csi |",
		"| `kube-system/edge-tls` | filled in by cert-manager; don't create by hand | cert-manager.io/Certificate kube-system/edge |",
		"| a redacted name in `kube-system` | every key | Pod kube-system/x |",
		"The table lists only the Secrets the exported objects name",
		"The source cluster may hold others nothing here names, like Argo CD's repository credentials or Secrets an operator reads by name",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, got)
		}
	}
	// checking shop's Secrets, which were read and are in the export, arent in the table
	if strings.Contains(got, "shop/db") || strings.Contains(got, "| `kube-system/"+redact.Placeholder) {
		t.Errorf("RESTORE.md has shop/db or the placeholder as a name:\n%s", got)
	}
	// checking every namespace refused lists all of them
	got = unlistedRestore(t, "Secrets weren't listed (the cluster's role refuses it)",
		[]*snapshotv1alpha1.Unread{{Kind: "Secret", Reason: snapshotv1alpha1.UnreadReason_UNREAD_REASON_FORBIDDEN}}, refs...)
	if !strings.Contains(got, "`shop/db`") || !strings.Contains(got, "`kube-system/cloud-creds`") {
		t.Errorf("refused everywhere, RESTORE.md lacks a Secret:\n%s", got)
	}
	// checking only shop's references, with kube-system refused, say none is named there
	got = unlistedRestore(t, "Secrets weren't listed in 1 namespace: kube-system (the cluster's role refuses it)",
		[]*snapshotv1alpha1.Unread{{Namespace: "kube-system", Kind: "Secret"}}, refs[3])
	if !strings.Contains(got, "No exported object names a Secret in those namespaces.") {
		t.Errorf("RESTORE.md:\n%s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
