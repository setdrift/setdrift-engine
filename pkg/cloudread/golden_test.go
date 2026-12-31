// checks cloud_read as a snapshot carries it against golden files, one per cloud, and that a snapshot with no cloud read still parses
// run `make golden` to rewrite the files after an intended change, then review the diff

package cloudread

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// update rewrites testdata/cloud_read_*.json instead of comparing against them, make golden sets it
var update = flag.Bool("update", false, "rewrite testdata/cloud_read_*.json")

// goldenAt is the time every golden snapshot was taken and read
var goldenAt = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// goldenSnapshot takes a cloud, the identity read as and the inventory the read filled, and gives back a snapshot whose cloud_read
// records one call read, one denied, one throttled and one not made in time, so every field and a PARTIAL state show
func goldenSnapshot(cloud, identity string, inv *snapshotv1alpha1.Inventory, permissions [4]string) *snapshotv1alpha1.Snapshot {
	var r Recorder
	r.add(permissions[0], Read, 2)
	r.add(permissions[1], Denied, 1)
	r.add(permissions[2], Throttled, 1)
	r.SkipUnmade([]string{permissions[3]})
	inv.CloudRead = Result(&r, "setdrift-cli", cloud, identity, goldenAt, inv)
	return &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Id: "golden", CapturedAt: inv.CloudRead.ReadAt,
		Cluster: &snapshotv1alpha1.Cluster{Name: "shop"}, Inventory: inv}
}

// goldens are the snapshots the golden files hold, by cloud
func goldens() map[string]*snapshotv1alpha1.Snapshot {
	return map[string]*snapshotv1alpha1.Snapshot{
		AWS: goldenSnapshot(AWS, "arn:aws:iam::111122223333:role/acme-cloud-read",
			&snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{AccountId: "111122223333", Region: "us-east-1", ClusterName: "shop",
				OidcIssuer: "https://oidc.eks.us-east-1.amazonaws.com/id/EXAMPLED539D4633E53DE1B71EXAMPLE"}},
			[4]string{"eks:DescribeCluster", "iam:GetRole", "eks:ListAddons", "ec2:DescribeVpcs"}),
		Azure: goldenSnapshot(Azure, "11111111-1111-1111-1111-111111111111",
			&snapshotv1alpha1.Inventory{Azure: &snapshotv1alpha1.AzureInventory{SubscriptionId: "00000000-0000-0000-0000-000000000000", Location: "eastus",
				ClusterName: "shop", OidcIssuer: "https://eastus.oic.prod-aks.azure.com/00000000-0000-0000-0000-000000000000/11111111-1111-1111-1111-111111111111/"}},
			[4]string{"Microsoft.ContainerService/managedClusters/read", "Microsoft.Authorization/roleAssignments/read",
				"Microsoft.ManagedIdentity/userAssignedIdentities/read", "Microsoft.Authorization/roleDefinitions/read"}),
		GCP: goldenSnapshot(GCP, "example-project.svc.id.goog",
			&snapshotv1alpha1.Inventory{Gcp: &snapshotv1alpha1.GcpInventory{ProjectId: "example-project", Location: "us-central1-a", ClusterName: "shop"}},
			[4]string{"container.clusters.get", "resourcemanager.projects.getIamPolicy", "iam.serviceAccounts.getIamPolicy", "iam.roles.get"}),
	}
}

// check each cloud's cloud_read against its golden file, and that the file parses back to the same snapshot as JSON and as protobuf
func TestCloudReadGolden(t *testing.T) {
	for cloud, snap := range goldens() {
		t.Run(cloud, func(t *testing.T) {
			got, err := snapshot.MarshalInspectJSON(snap)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			file := filepath.Join("testdata", "cloud_read_"+cloud+".json")
			// checking if -update was given, if so the golden file is rewritten
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("%v, run make golden", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("cloud_read for %s differs from %s, run make golden and review the diff\ngot:\n%s", cloud, file, got)
			}
			back, err := snapshot.Parse(want)
			if err != nil {
				t.Fatal(err)
			}
			if !proto.Equal(back, snap) {
				t.Errorf("%s doesn't parse back to the snapshot it holds", file)
			}
			b, err := snapshot.Marshal(snap)
			if err != nil {
				t.Fatal(err)
			}
			if back, err = snapshot.Parse(b); err != nil || !proto.Equal(back, snap) {
				t.Errorf("the protobuf doesn't parse back: %v", err)
			}
		})
	}
}

// check that a snapshot without cloud access, as export writes it without --cloud and as a version before cloud_read wrote it, still parses
// and leaves cloud_read empty, and that its JSON names no cloudRead, so a reader can tell no read from a failed one
func TestNoCloudReadStillParses(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{SchemaVersion: snapshot.SchemaVersion, Id: "golden", Cluster: &snapshotv1alpha1.Cluster{Name: "shop"},
		Inventory: &snapshotv1alpha1.Inventory{SecretReferences: []*snapshotv1alpha1.SecretReference{{Namespace: "shop", Name: "orders"}}}}
	b, err := snapshot.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	js, err := snapshot.MarshalInspectJSON(snap)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(js, []byte("cloudRead")) {
		t.Errorf("a snapshot with no cloud read names cloudRead:\n%s", js)
	}
	for name, in := range map[string][]byte{"protobuf": b, "JSON": js} {
		back, err := snapshot.Parse(in)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if back.GetInventory().GetCloudRead() != nil {
			t.Errorf("%s: cloud_read is %v, want none", name, back.GetInventory().GetCloudRead())
		}
	}
	// the golden corpus's snapshots were taken without --cloud, every one must still parse
	files, err := filepath.Glob("../../testdata/corpus/*/expected/snapshot.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no corpus snapshots: %v", errors.Join(err, errors.New("glob matched none")))
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if s, err := snapshot.Parse(b); err != nil || s.GetInventory().GetCloudRead() != nil {
			t.Errorf("%s: %v, cloud_read %v", f, err, s.GetInventory().GetCloudRead())
		}
	}
}

// check the GKE issuer ClusterOf builds against the form GKE's own discovery document gives
// oracle: GET /.well-known/openid-configuration on the standing GKE fixture, read-only on 2026-12-31, gave
// https://container.googleapis.com/v1/projects/<project>/locations/<zone>/clusters/<name>, a zonal cluster's zone as its location
func TestGKEIssuerForm(t *testing.T) {
	inv := &snapshotv1alpha1.Inventory{Gcp: &snapshotv1alpha1.GcpInventory{ProjectId: "example-project", Location: "us-central1-a", ClusterName: "shop"}}
	if got, want := ClusterOf(GCP, inv).GetIssuer(), "https://container.googleapis.com/v1/projects/example-project/locations/us-central1-a/clusters/shop"; got != want {
		t.Errorf("issuer %s, want %s", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
