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
			`azcopy copy "https://f1234abcd.file.core.windows.net/pvc-2" "https://$DST_ACCOUNT.file.core.windows.net/pvc-2" --recursive --preserve-permissions=true --preserve-info=true`,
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

// check that a copied share's new account is one the target cluster can read: its kubelet identity gets a role reading the key, no key is printed, and the share keeps its size
// kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/azurefile.go:1046-1070 reads an SMB share's key with the cluster's identity when no Secret holds it
func TestCopiedShareReadable(t *testing.T) {
	s := ownedSnapshot("MC_acme_prod_eastus2")
	s.Inventory.Volumes[1].Capacity = "50Gi"
	got := emitPlaybooks(t, s, "platform/azure/aks/RESTORE.md")
	for _, want := range []string{
		`KUBELET_ID=$(az aks show -g "$DST_RG" -n "$DST_CLUSTER" --query identityProfile.kubeletidentity.objectId -o tsv)`,
		`az role assignment create --assignee-object-id "$KUBELET_ID" --assignee-principal-type ServicePrincipal --role "Reader and Data Access"`,
		"--name pvc-2 --enabled-protocols SMB --quota 50   # a Premium share starts at 100",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "keys list") || strings.Contains(got, "account-key") {
		t.Errorf("RESTORE.md reads a key:\n%s", got)
	}
}

// check that an NFS share, by its class's protocol, is made NFS and copied as NFS, with a note on what AzCopy copies of it
func TestCopiedNFSShare(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", NodeResourceGroup: "MC_acme_prod_eastus2"})
	s = withVolume(s, "azurefile-nfs", "file.csi.azure.com", `{"protocol":"nfs"}`, "file.csi.azure.com", "MC_acme_prod_eastus2#f1234abcd#pvc-3###shop", "")
	got := emitPlaybooks(t, s, "platform/azure/aks/RESTORE.md")
	for _, want := range []string{"--name pvc-3 --enabled-protocols NFS", "--from-to=FileNFSFileNFS", "are NFS. AzCopy copies an NFS share only between"} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, got)
		}
	}
}

// check that without the node resource group's name, which --cloud reads, RESTORE.md prints it, so disks and shares in one of a custom name are still copied
func TestNodeResourceGroupChecked(t *testing.T) {
	got := emitPlaybooks(t, ownedSnapshot(""), "platform/azure/aks/RESTORE.md")
	for _, want := range []string{"**Check the source's node resource group.**", "az aks show -g acme-prod -n prod --query nodeResourceGroup -o tsv", "The disks and shares are in `acme-data`."} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, got)
		}
	}
	if got := emitPlaybooks(t, ownedSnapshot("MC_acme_prod_eastus2"), "platform/azure/aks/RESTORE.md"); strings.Contains(got, "Check the source's node resource group") {
		t.Errorf("named node resource group still checked:\n%s", got)
	}
}

// check that an NFS share's restored volume asks for protocol nfs, which the Azure Files driver reads from the volume alone, mounting SMB without it, and an SMB share's asks for nothing
// kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/nodeserver.go:373-378 and 492-494
func TestNFSVolumeProtocol(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", NodeResourceGroup: "MC_acme_prod_eastus2"})
	s = withVolume(s, "azurefile-nfs", "file.csi.azure.com", `{"protocol":"nfs"}`, "file.csi.azure.com", "MC_acme_prod_eastus2#f1234abcd#pvc-3###shop", "")
	d := &restoreData{s: s}
	if got := d.volumeAttributes(s.Inventory.Volumes[0]); got["protocol"] != "nfs" {
		t.Fatalf("attributes %v", got)
	}
	b, err := restoreVolume(s.Inventory.Volumes[0], d.volumeAttributes(s.Inventory.Volumes[0]))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "volumeAttributes:\n      protocol: nfs") {
		t.Errorf("volume file:\n%s", b)
	}
	// an SMB share's gets its class's parameters, as dynamic provisioning gives them, and a disk's none
	smb := withVolume(aksSnapshot(&snapshotv1alpha1.AzureInventory{}), "azurefile-csi", "file.csi.azure.com", `{"skuName":"Premium_LRS"}`, "file.csi.azure.com", "MC_acme_prod_eastus2#f1234abcd#pvc-4", "")
	if got := (&restoreData{s: smb}).volumeAttributes(smb.Inventory.Volumes[0]); len(got) != 1 || got["skuName"] != "Premium_LRS" {
		t.Errorf("SMB attributes %v", got)
	}
	disk := withVolume(aksSnapshot(&snapshotv1alpha1.AzureInventory{}), "managed-csi", "disk.csi.azure.com", `{"skuName":"Premium_LRS"}`, "disk.csi.azure.com", azureHandle, "")
	if got := (&restoreData{s: disk}).volumeAttributes(disk.Inventory.Volumes[0]); got != nil {
		t.Errorf("disk attributes %v", got)
	}
}

// check that a copied share's volume file carries its class's parameters as its volumeAttributes, as dynamic provisioning does, so encryptInTransit and mountPermissions survive,
// without the keys naming the source's account, which win over the handle, and that those naming its endpoint or key's Secret are held and said in RESTORE.md
// kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/controllerserver.go:901 and azurefile.go:900-924
func TestCopiedShareAttributes(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", NodeResourceGroup: "MC_acme_prod_eastus2"})
	s = withVolume(s, "azurefile-nfs", "file.csi.azure.com",
		`{"protocol":"nfs","encryptInTransit":"true","mountPermissions":"0750","storageAccount":"f1234abcd","resourceGroup":"MC_acme_prod_eastus2","server":"f1234abcd.privatelink.file.core.windows.net","csi.storage.k8s.io/provisioner-secret-name":"azure"}`,
		"file.csi.azure.com", "MC_acme_prod_eastus2#f1234abcd#pvc-3###shop", "")
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	vol := readFile(t, ClusterDir(dir, "prod"), "restore/volumes/shop/data-db-0.yaml")
	for _, want := range []string{"encryptInTransit: \"true\"", "mountPermissions: \"0750\"", "protocol: nfs"} {
		if !strings.Contains(vol, want) {
			t.Errorf("volume file lacks %q:\n%s", want, vol)
		}
	}
	for _, not := range []string{"storageAccount", "resourceGroup", "server", "provisioner-secret"} {
		if strings.Contains(vol, not) {
			t.Errorf("volume file has %q:\n%s", not, vol)
		}
	}
	if got := readFile(t, ClusterDir(dir, "prod"), "platform/azure/aks/RESTORE.md"); !strings.Contains(got, "The volume files of `shop/data-db-0` (`server`) leave out") {
		t.Errorf("RESTORE.md:\n%s", got)
	}
	// a share used in place, outside the node resource group, keeps its endpoint
	s.Inventory.Volumes[0].VolumeHandle = "acme-data#f1234abcd#pvc-3###shop"
	if got := (&restoreData{s: s}).volumeAttributes(s.Inventory.Volumes[0]); got["server"] == "" || got["storageAccount"] != "" {
		t.Errorf("in place %v", got)
	}
}

// check that a copied SMB share's settings that sign in as the source did, a managed identity, a workload identity's clientID or a key only from a Secret, and its key's Secret, are held,
// so the copy mounts with the new account's key read by the kubelet identity, and RESTORE.md says so in bold, with Managed Identity for SMB and the role to mount without the key again
// kubernetes-sigs/azurefile-csi-driver@v1.35.11 pkg/azurefile/azurefile.go:909-942, 978-981 and 1065, https://learn.microsoft.com/azure/aks/create-volume-azure-files#use-managed-identity-to-access-azure-files-storage
func TestCopiedShareSignIn(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", NodeResourceGroup: "MC_acme_prod_eastus2"})
	s = withVolume(s, "azurefile-mi", "file.csi.azure.com",
		`{"skuName":"Premium_LRS","mountWithManagedIdentity":"true","getAccountKeyFromSecret":"true","mountWithWorkloadIdentityToken":"true","clientID":"11111111-1111-1111-1111-111111111111","secretName":"shop-key","secretNamespace":"shop"}`,
		"file.csi.azure.com", "MC_acme_prod_eastus2#f1234abcd#pvc-4###shop", "")
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	vol := readFile(t, ClusterDir(dir, "prod"), "restore/volumes/shop/data-db-0.yaml")
	for _, not := range []string{"mountWithManagedIdentity", "getAccountKeyFromSecret", "mountWithWorkloadIdentityToken", "clientID", "secretName", "secretNamespace"} {
		if strings.Contains(vol, not) {
			t.Errorf("volume file has %q:\n%s", not, vol)
		}
	}
	got := readFile(t, ClusterDir(dir, "prod"), "platform/azure/aks/RESTORE.md")
	for _, want := range []string{
		"**The copies of `shop/data-db-0` (`getAccountKeyFromSecret`, `mountWithManagedIdentity`, `mountWithWorkloadIdentityToken`) mount with the new account's key",
		"--enable-smb-oauth true",
		"Storage File Data SMB MI Admin",
		"(`clientID`, `getAccountKeyFromSecret`, `mountWithManagedIdentity`, `mountWithWorkloadIdentityToken`, `secretName`, `secretNamespace`) leave out",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, got)
		}
	}
	// a share used in place keeps them
	s.Inventory.Volumes[0].VolumeHandle = "acme-data#f1234abcd#pvc-4###shop"
	if got := (&restoreData{s: s}).volumeAttributes(s.Inventory.Volumes[0]); got["mountWithManagedIdentity"] != "true" || got["clientID"] == "" {
		t.Errorf("in place %v", got)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
