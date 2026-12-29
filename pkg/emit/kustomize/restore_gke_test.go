// tests the GKE playbook, platform/gcp/gke/RESTORE.md, with and without what --cloud reads from Google Cloud

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// gkeSnapshot takes what --cloud read from Google Cloud, nil for none, and builds a snapshot of a GKE cluster with a ServiceAccount whose annotation names a Google service account, for the tests below
func gkeSnapshot(g *snapshotv1alpha1.GcpInventory) *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{
		Cluster:  &snapshotv1alpha1.Cluster{Name: "prod", Platform: "gke"},
		Producer: &snapshotv1alpha1.Producer{Version: "test"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "orders",
				ManifestJson: `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"orders","namespace":"shop","annotations":{"iam.gke.io/gcp-service-account":"orders@example-project.iam.gserviceaccount.com"}}}`},
		},
		Inventory: &snapshotv1alpha1.Inventory{Gcp: g},
	}
}

// check that the GKE playbook lists the source's settings, turns on what workload identity needs, and binds the new pool's ServiceAccounts
func TestGKEPlaybook(t *testing.T) {
	s := gkeSnapshot(&snapshotv1alpha1.GcpInventory{
		ProjectId: "example-project", ClusterName: "prod", Location: "us-central1", KubernetesVersion: "1.31.4-gke.1000", ReleaseChannel: "REGULAR",
		WorkloadPool: "example-project.svc.id.goog",
		Network:      &snapshotv1alpha1.GkeNetwork{Network: "projects/example-project/global/networks/acme-vpc", DatapathProvider: "ADVANCED_DATAPATH", PodCidr: "10.4.0.0/14"},
		Addons:       []string{"gcsFuseCsiDriverConfig", "somethingNew"},
		NodePools: []*snapshotv1alpha1.GkeNodePool{{Name: "web", MachineType: "e2-standard-4", Count: 1, MinCount: 1, MaxCount: 5, Spot: true,
			Locations: []string{"us-central1-a", "us-central1-b"}}},
		GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: "orders@example-project.iam.gserviceaccount.com",
			ServiceAccounts: []string{"shop/orders"}, WorkloadIdentityUsers: []string{"shop/orders"}, ProjectRoles: []string{"roles/storage.objectViewer"}}},
		DirectGrants: []*snapshotv1alpha1.WorkloadGrant{{ServiceAccount: "shop/*", Role: "roles/logging.logWriter"},
			{ServiceAccount: "shop/cart", Role: "roles/pubsub.publisher"}, {ServiceAccount: "shop/cart", Role: "roles/secretmanager.secretAccessor (when db only)"}},
		Errors: []string{"IAM policy of x: PERMISSION_DENIED, no"},
	})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	generic := readFile(t, root, "RESTORE.md")
	gke := readFile(t, root, "platform/gcp/gke/RESTORE.md")
	// checking if the generic RESTORE.md doesnt point to the GKE playbook or holds gcloud commands, if so the GKE steps landed in the wrong file
	if !strings.Contains(generic, "platform/gcp/gke/RESTORE.md") || !strings.Contains(generic, "**If the new cluster is GKE too**") || strings.Contains(generic, "gcloud ") {
		t.Errorf("generic RESTORE.md doesn't point to the GKE steps, or has gcloud commands:\n%s", generic)
	}
	// checking the GKE playbook has each line
	for _, want := range []string{
		"DST_PROJECT='<target-project-id>'", "| Network | `acme-vpc` |", "| Dataplane | `Dataplane V2` |", "| Release channel | `REGULAR` |",
		"| Node pool `web` | `e2-standard-4, 1 to 5 nodes per zone, spot, zones us-central1-a, us-central1-b` |",
		`--workload-pool "$DST_PROJECT.svc.id.goog"`,
		"--update-addons GcsFuseCsiDriver=ENABLED", "by GKE's name: `somethingNew`",
		"IAM policy of x: PERMISSION_DENIED",
		"**A new cluster in the same project\nneeds no change here**",
		`gcloud iam service-accounts add-iam-policy-binding orders@example-project.iam.gserviceaccount.com --role roles/iam.workloadIdentityUser`,
		`--member "serviceAccount:$DST_PROJECT.svc.id.goog[shop/orders]"`,
		"- `roles/storage.objectViewer`",
		`gcloud projects add-iam-policy-binding example-project --role=roles/pubsub.publisher`,
		`--member "principal://iam.googleapis.com/projects/$DST_PROJECT_NUMBER/locations/global/workloadIdentityPools/$DST_PROJECT.svc.id.goog/subject/ns/shop/sa/cart"`,
		`--member "principalSet://iam.googleapis.com/projects/$DST_PROJECT_NUMBER/locations/global/workloadIdentityPools/$DST_PROJECT.svc.id.goog/namespace/shop"`,
		"- `roles/secretmanager.secretAccessor (when db only)` for `shop/cart`",
	} {
		// checking if the line is missing from the GKE playbook
		if !strings.Contains(gke, want) {
			t.Errorf("GKE RESTORE.md lacks %q:\n%s", want, gke)
		}
	}
}

// check that without --cloud the GKE playbook says how to see the settings and names the service accounts
func TestGKEPlaybookWithoutCloud(t *testing.T) {
	dir := t.TempDir()
	if err := (Emitter{}).Emit(gkeSnapshot(nil), dir); err != nil {
		t.Fatal(err)
	}
	gke := readFile(t, ClusterDir(dir, "prod"), "platform/gcp/gke/RESTORE.md")
	// checking the GKE playbook has each line
	for _, want := range []string{"Export with `--cloud`", "gcloud container clusters describe prod --location '<source-location>'",
		"These service accounts act as a Google service account: `shop/orders`"} {
		// checking if the line is missing from the GKE playbook
		if !strings.Contains(gke, want) {
			t.Errorf("GKE RESTORE.md lacks %q:\n%s", want, gke)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
