// tests the AKS playbook, platform/azure/aks/RESTORE.md, with and without what --cloud reads from Azure

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// aksSnapshot takes what --cloud read from Azure, nil for none, and builds a snapshot of a AKS cluster with a ServiceAccount whose annotation names a managed identity, for the tests below
func aksSnapshot(az *snapshotv1alpha1.AzureInventory) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod", Platform: "aks"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "orders",
				ManifestJson: `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"orders","namespace":"shop","annotations":{"azure.workload.identity/client-id":"11111111-1111-1111-1111-111111111111"}}}`},
		},
		Inventory: &snapshotv1alpha1.Inventory{Azure: az},
	}
}

// check that the AKS playbook lists the source's settings, turns on what workload identity needs, and adds a federated credential per identity
func TestAKSPlaybook(t *testing.T) {
	s := aksSnapshot(&snapshotv1alpha1.AzureInventory{
		ClusterName: "prod", ResourceGroup: "acme-prod", KubernetesVersion: "1.31.2", SkuTier: "Standard",
		OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/", WorkloadIdentity: true,
		Network:   &snapshotv1alpha1.AksNetwork{Plugin: "azure", PluginMode: "overlay", Policy: "cilium", PodCidr: "10.244.0.0/16"},
		Addons:    []string{"azureKeyvaultSecretsProvider", "somethingNew"},
		NodePools: []*snapshotv1alpha1.AksNodePool{{Name: "user", Mode: "User", OsType: "Linux", VmSize: "Standard_D4s_v5", Count: 3, MinCount: 2, MaxCount: 6, Zones: []string{"1", "2"}}},
		ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ResourceGroup: "acme-identities", ServiceAccounts: []string{"shop/orders"},
			FederatedCredentials: []*snapshotv1alpha1.FederatedCredential{{Name: "prod-orders", Subject: "system:serviceaccount:shop:orders", Audiences: []string{"api://AzureADTokenExchange"}}},
			RoleAssignments:      []*snapshotv1alpha1.RoleAssignment{{Role: "Storage Blob Data Reader", Scope: "/subscriptions/x/resourceGroups/acme-data"}}}},
		Errors: []string{"role definition abc: AuthorizationFailed, no"},
	})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	generic := readFile(t, root, "RESTORE.md")
	aks := readFile(t, root, "platform/azure/aks/RESTORE.md")
	// checking if the generic RESTORE.md doesnt point to the AKS playbook or holds az commands, if so the AKS steps landed in the wrong file
	if !strings.Contains(generic, "platform/azure/aks/RESTORE.md") || !strings.Contains(generic, "**If the new cluster is AKS too**") || strings.Contains(generic, "az ") {
		t.Errorf("generic RESTORE.md doesn't point to the AKS steps, or has az commands:\n%s", generic)
	}
	// checking the AKS playbook has each line
	for _, want := range []string{
		"DST_CLUSTER='<target-aks-cluster-name>'", "| Network plugin | `azure overlay` |", "| Pod range | `10.244.0.0/16` |",
		"| Node pool `user` | `User Linux Standard_D4s_v5, 2 to 6 nodes, zones 1, 2` |",
		`az aks update -g "$DST_RG" -n "$DST_CLUSTER" --enable-oidc-issuer --enable-workload-identity`,
		"--addons azure-keyvault-secrets-provider", "by Azure's name: `somethingNew`",
		"role definition abc: AuthorizationFailed",
		`az identity federated-credential create --name=prod-orders-"$DST_CLUSTER" --identity-name=orders --resource-group=acme-identities`,
		`--issuer "$DST_ISSUER" --subject=system:serviceaccount:shop:orders --audiences api://AzureADTokenExchange`,
		"- `Storage Blob Data Reader` on `/subscriptions/x/resourceGroups/acme-data`",
	} {
		// checking if the line is missing from the AKS playbook
		if !strings.Contains(aks, want) {
			t.Errorf("AKS RESTORE.md lacks %q:\n%s", want, aks)
		}
	}
}

// check that without --cloud the AKS playbook says how to see the settings and names the service accounts
func TestAKSPlaybookWithoutCloud(t *testing.T) {
	s := aksSnapshot(nil)
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	aks := readFile(t, ClusterDir(dir, "prod"), "platform/azure/aks/RESTORE.md")
	// checking the AKS playbook has each line
	for _, want := range []string{"Export with `--cloud`", "az aks show -g '<source-resource-group>' --name=prod", "These service accounts use a managed identity: `shop/orders`"} {
		// checking if the line is missing from the AKS playbook
		if !strings.Contains(aks, want) {
			t.Errorf("AKS RESTORE.md lacks %q:\n%s", want, aks)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
