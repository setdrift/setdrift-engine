// checks that RESTORE.md never says no ServiceAccount or credential trusts an identity when the export couldn't read who does

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// check each cloud's identity step for an identity whose trust was read with none, read with some, and not read
// only a read with none may say it has no effect; not read says it isn't known and how to see it on the source
func TestUnreadTrustIsNotNone(t *testing.T) {
	const email = "orders@example-project.iam.gserviceaccount.com"
	gke := func(ga *snapshotv1alpha1.GoogleServiceAccount) string {
		ga.Email, ga.ServiceAccounts = email, []string{"shop/orders"}
		s := gkeSnapshot(&snapshotv1alpha1.GcpInventory{ProjectId: "example-project", ClusterName: "prod", Location: "us-central1",
			WorkloadPool: "example-project.svc.id.goog", GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{ga}})
		dir := t.TempDir()
		if err := (Emitter{}).Emit(s, dir); err != nil {
			t.Fatal(err)
		}
		return readFile(t, ClusterDir(dir, "prod"), "platform/gcp/gke/RESTORE.md")
	}
	aks := func(mi *snapshotv1alpha1.ManagedIdentity) string {
		mi.Name, mi.ResourceGroup, mi.ServiceAccounts = "orders", "acme-identities", []string{"shop/orders"}
		s := aksSnapshot(&snapshotv1alpha1.AzureInventory{ClusterName: "prod", ResourceGroup: "acme-prod", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/t/i/",
			WorkloadIdentity: true, ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{mi}})
		dir := t.TempDir()
		if err := (Emitter{}).Emit(s, dir); err != nil {
			t.Fatal(err)
		}
		return readFile(t, ClusterDir(dir, "prod"), "platform/azure/aks/RESTORE.md")
	}
	const gkeNone, gkeUnknown = "no effect on the source", "Its IAM policy wasn't read"
	const aksNone, aksUnknown = "It has no federated credential for the source's issuer", "Its federated credentials weren't read"
	cred := []*snapshotv1alpha1.FederatedCredential{{Name: "prod-orders", Subject: "system:serviceaccount:shop:orders"}}
	for _, c := range []struct {
		name, doc, want string
		not             []string
	}{
		{"GKE read, none", gke(&snapshotv1alpha1.GoogleServiceAccount{PolicyRead: true}), gkeNone, []string{gkeUnknown}},
		{"GKE read, one", gke(&snapshotv1alpha1.GoogleServiceAccount{PolicyRead: true, WorkloadIdentityUsers: []string{"shop/orders"}}),
			"add-iam-policy-binding", []string{gkeNone, gkeUnknown}},
		{"GKE not read", gke(&snapshotv1alpha1.GoogleServiceAccount{}), "gcloud iam service-accounts get-iam-policy " + email, []string{gkeNone}},
		{"AKS read, none", aks(&snapshotv1alpha1.ManagedIdentity{FederatedCredentialsRead: true}), aksNone, []string{aksUnknown}},
		{"AKS read, one", aks(&snapshotv1alpha1.ManagedIdentity{FederatedCredentialsRead: true, FederatedCredentials: cred}),
			"az identity federated-credential create", []string{aksNone, aksUnknown}},
		{"AKS not read", aks(&snapshotv1alpha1.ManagedIdentity{}), "az identity federated-credential list --identity-name=orders", []string{aksNone}},
	} {
		if !strings.Contains(c.doc, c.want) {
			t.Errorf("%s: RESTORE.md lacks %q:\n%s", c.name, c.want, c.doc)
		}
		for _, n := range c.not {
			if strings.Contains(c.doc, n) {
				t.Errorf("%s: RESTORE.md says %q:\n%s", c.name, n, c.doc)
			}
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
