// tests the identity report export writes, the template per identity and the sentences in the platform's playbook

package kustomize

import (
	"encoding/json"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/identity"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check that an identity whose permissions --cloud read gets its template in platform/<cloud>/identities/ and a line in the playbook
func TestIdentityReport(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", WorkloadIdentity: true,
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ResourceGroup: "acme-identities", ServiceAccounts: []string{"shop/orders"},
			RoleAssignments: []*snapshotv1alpha1.RoleAssignment{{Role: "Storage Blob Data Reader", Scope: "/subscriptions/x/resourceGroups/acme-data/providers/Microsoft.Storage/storageAccounts/acmeorders",
				DataActions: []string{"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"}}}}}})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	aks := readFile(t, root, "platform/azure/aks/RESTORE.md")
	want := "- `shop/orders` uses managed identity `orders` to reach Azure Storage with Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read on `storageAccounts/acmeorders` (Storage Blob Data Reader)"
	// checking if the playbook lacks the section or the identity's line, if so the report wasnt written there
	if !strings.Contains(aks, "What each identity can do") || !strings.Contains(aks, want) {
		t.Errorf("AKS RESTORE.md lacks the identity report:\n%s", aks)
	}
	var r identity.Report
	if err := json.Unmarshal([]byte(readFile(t, root, "platform/azure/identities/shop-orders.json")), &r); err != nil {
		t.Fatal(err)
	}
	// checking if the template names a different identity or statement, if so it was written wrong
	if r.Identity != "orders" || len(r.Statements) != 1 || r.Statements[0].From != "Storage Blob Data Reader" {
		t.Errorf("template: %+v", r)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
