// tests that RESTORE.md always copies what's in the source AKS cluster's node resource group, which AKS deletes with the cluster

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// ownedSnapshot is an AKS snapshot with a disk and a file share in the node resource group MC_acme_prod_eastus2, and a disk outside it
func ownedSnapshot(nrg string) *snapshotv1alpha1.Snapshot {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", NodeResourceGroup: nrg})
	s = withVolume(s, "managed-csi", "disk.csi.azure.com", `{"skuName":"Premium_LRS"}`, "disk.csi.azure.com", azureHandle, "eastus2-1")
	s.Inventory.Volumes = append(s.Inventory.Volumes,
		&snapshotv1alpha1.Volume{Namespace: "shop", Claim: "uploads", StorageClass: "azurefile-csi", Driver: "file.csi.azure.com", VolumeHandle: "MC_acme_prod_eastus2#f1234abcd#pvc-2###shop"},
		&snapshotv1alpha1.Volume{Namespace: "shop", Claim: "kept", StorageClass: "managed-csi", Driver: "disk.csi.azure.com",
			VolumeHandle: "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/acme-data/providers/Microsoft.Compute/disks/kept"})
	return s
}

// check that the disk and the share in the node resource group are copied, never offered for reuse, and the disk outside it still is
// kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/controllerserver.go:511-513 puts a share in the node resource group when its class names no group
func TestNodeResourceGroupCopied(t *testing.T) {
	for _, nrg := range []string{"", "MC_acme_prod_eastus2"} {
		got := emitPlaybooks(t, ownedSnapshot(nrg), "platform/azure/aks/RESTORE.md")
		for _, want := range []string{
			"Copy, don't reuse, the disks of `shop/data-db-0`",
			"**Azure Files shares.** These shares are in the source cluster's node",
			`azcopy copy "https://f1234abcd.file.core.windows.net/pvc-2" "https://$DST_ACCOUNT.file.core.windows.net/pvc-2" --recursive`,
			`NEW="$DST_ACCOUNT_RG#$DST_ACCOUNT#pvc-2"`,
		} {
			if !strings.Contains(got, want) {
				t.Errorf("node resource group %q: RESTORE.md lacks %q:\n%s", nrg, want, got)
			}
		}
	}
	// a node resource group of its own name, --cloud read, makes the MC_ one an ordinary group
	if got := emitPlaybooks(t, ownedSnapshot("acme-prod-nodes"), "platform/azure/aks/RESTORE.md"); strings.Contains(got, "Copy, don't reuse") || strings.Contains(got, "Azure Files shares") {
		t.Errorf("named node resource group:\n%s", got)
	}
}

// check that a share whose account isn't a name Azure allows gets no command, only a line to copy it by hand
func TestOddShareNotWritten(t *testing.T) {
	s := ownedSnapshot("")
	s.Inventory.Volumes[1].VolumeHandle = "MC_acme_prod_eastus2#evil$(id)#pvc-2"
	got := emitPlaybooks(t, s, "platform/azure/aks/RESTORE.md")
	if strings.Contains(got, "$(id)") && strings.Contains(got, "azcopy copy \"https://evil") {
		t.Errorf("odd account written:\n%s", got)
	}
	if !strings.Contains(got, "Copy each the same way by hand") {
		t.Errorf("no by-hand line:\n%s", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
