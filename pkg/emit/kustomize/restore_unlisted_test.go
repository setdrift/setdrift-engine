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

// check that RESTORE.md's note says where Secrets werent listed from the scope, as its table does, never from the first finding, which can say less
// before, a read with one finding naming kube-system and a fetch in full refused everywhere had a note on kube-system above a table of every namespace
func TestRestoreUnlistedNoteMatchesTable(t *testing.T) {
	refs := []*snapshotv1alpha1.SecretReference{
		{Namespace: "kube-system", Name: "cloud-creds", Keys: []string{"key"}, ReferencedBy: []string{"apps/Deployment kube-system/csi"}},
		{Namespace: "shop", Name: "db", Keys: []string{"password"}, ReferencedBy: []string{"apps/Deployment shop/web"}},
	}
	got := unlistedRestore(t, "Secrets weren't listed in 1 namespace: kube-system (the cluster's role refuses it)",
		[]*snapshotv1alpha1.Unread{{Namespace: "kube-system", Kind: "Secret"}, {Kind: "Secret"}}, refs...)
	if !strings.Contains(got, "Secrets weren't listed (the cluster's role refuses it).") || strings.Contains(got, "1 namespace: kube-system") || !strings.Contains(got, "`shop/db`") {
		t.Errorf("unread everywhere, RESTORE.md:\n%s", got)
	}
	got = unlistedRestore(t, "Secrets weren't listed (the cluster's role refuses it)",
		[]*snapshotv1alpha1.Unread{{Namespace: "kube-system", Kind: "Secret"}, {Namespace: "web", Kind: "Secret"}}, refs...)
	if !strings.Contains(got, "Secrets weren't listed in 2 namespaces: `kube-system`, `web` (the cluster's role refuses it).") || strings.Contains(got, "`shop/db`") {
		t.Errorf("unread in two, RESTORE.md:\n%s", got)
	}
}

// check the keys a controller writes arent listed to supply, the keys other objects name beyond them are, and a controller that writes every key leaves none
func TestRestoreUnlistedFilledKeys(t *testing.T) {
	refs := []*snapshotv1alpha1.SecretReference{
		{Namespace: "shop", Name: "edge-tls", Keys: []string{"api-password", "ca.crt", "tls.crt", "tls.key"}, FilledBy: "cert-manager", FilledKeys: []string{"ca.crt", "tls.crt", "tls.key"}, ReferencedBy: []string{"apps/Deployment shop/web", "cert-manager.io/Certificate shop/edge"}},
		{Namespace: "shop", Name: "synced", Keys: []string{"token"}, AllKeys: true, FilledBy: "External Secrets Operator", ReferencedBy: []string{"external-secrets.io/ExternalSecret shop/synced"}},
		// M-3, an ExternalSecret with creationPolicy Merge, the person makes the Secret with the keys it doesnt merge
		{Namespace: "shop", Name: "merged", Keys: []string{"password", "user-supplied"}, MergedBy: "External Secrets Operator", FilledKeys: []string{"password"}, ReferencedBy: []string{"apps/Deployment shop/web", "external-secrets.io/ExternalSecret shop/merged"}},
		{Namespace: "shop", Name: "merged-only", Keys: []string{"password"}, MergedBy: "External Secrets Operator", FilledKeys: []string{"password"}, ReferencedBy: []string{"external-secrets.io/ExternalSecret shop/merged-only"}},
		{Namespace: "shop", Name: "merged-all", AllKeys: true, MergedBy: "External Secrets Operator", ReferencedBy: []string{"external-secrets.io/ExternalSecret shop/merged-all"}},
		{Namespace: "shop", Name: "merged-env", Keys: []string{"password"}, AllKeys: true, MergedBy: "External Secrets Operator", FilledKeys: []string{"password"}, ReferencedBy: []string{"apps/Deployment shop/web"}},
	}
	got := strings.Join(strings.Fields(unlistedRestore(t, "", []*snapshotv1alpha1.Unread{{Kind: "Secret"}}, refs...)), " ")
	for _, want := range []string{
		"| `shop/edge-tls` | `api-password`; cert-manager fills in the rest |",
		"| `shop/synced` | filled in by External Secrets Operator; don't create by hand |",
		"| `shop/merged` | create it with `user-supplied`; External Secrets Operator merges `password` |",
		"| `shop/merged-only` | create it empty; External Secrets Operator merges `password` |",
		"| `shop/merged-all` | create it empty; External Secrets Operator merges every key it's given |",
		"| `shop/merged-env` | create it with every other key; External Secrets Operator merges `password` |",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, got)
		}
	}
}

// check RESTORE.md's note keeps the why in parentheses when every SECRETS_NOT_LISTED finding gives the same one, and leaves it out when they differ
func TestRestoreUnlistedSameWhy(t *testing.T) {
	for name, c := range map[string]struct {
		whys []string
		want string
	}{
		"same":      {[]string{" (the cluster's role refuses it)", " (the cluster's role refuses it)"}, "Secrets weren't listed (the cluster's role refuses it)."},
		"different": {[]string{" (the cluster's role refuses it)", " (the cluster couldn't say)"}, "Secrets weren't listed."},
	} {
		s := &snapshotv1alpha1.Snapshot{
			Cluster:   &snapshotv1alpha1.Cluster{Name: "shop"},
			Producer:  &snapshotv1alpha1.Producer{Version: "test"},
			Resources: []*snapshotv1alpha1.Resource{configMap("shop", "settings", "")},
			Findings: []*snapshotv1alpha1.Finding{{Code: "SECRETS_NOT_LISTED", Message: "Secrets weren't listed" + c.whys[0]},
				{Code: "SECRETS_NOT_LISTED", Message: "Secrets weren't listed in full" + c.whys[1]}},
			Scope: &snapshotv1alpha1.ReadScope{Unread: []*snapshotv1alpha1.Unread{{Kind: "Secret"}}},
		}
		dir := t.TempDir()
		if err := (Emitter{SourceContext: "shop-ctx"}).Emit(s, dir); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, ClusterDir(dir, "shop"), "RESTORE.md"); !strings.Contains(got, c.want) {
			t.Errorf("%s: RESTORE.md lacks %q:\n%s", name, c.want, got)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
