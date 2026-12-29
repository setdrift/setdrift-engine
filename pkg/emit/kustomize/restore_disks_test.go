// tests the snapshot and copy commands for EBS volumes, Azure managed disks and persistent disks, in the AWS, AKS and GKE playbooks and in RESTORE.md itself

package kustomize

import (
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// withVolume takes a snapshot and adds a StatefulSet's claim on the volume with the given driver, handle and zone, and the class it uses with its parameters
func withVolume(s *snapshotv1alpha1.Snapshot, class, provisioner, params, driver, handle, zone string) *snapshotv1alpha1.Snapshot {
	s.Resources = append(s.Resources, &snapshotv1alpha1.Resource{ApiVersion: "storage.k8s.io/v1", Kind: "StorageClass", Name: class,
		ManifestJson: `{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"name":"` + class + `"},"provisioner":"` + provisioner + `","parameters":` + params + `}`})
	s.Inventory.Volumes = append(s.Inventory.Volumes, &snapshotv1alpha1.Volume{Namespace: "shop", Claim: "data-db-0", PersistentVolume: "pvc-1", StorageClass: class,
		Capacity: "10Gi", AccessModes: []string{"ReadWriteOnce"}, Driver: driver, VolumeHandle: handle, Zone: zone, ReclaimPolicy: "Retain", StatefulSet: "db"})
	return s
}

// azureHandle is a managed disk's resource ID with a placeholder subscription
const azureHandle = "/subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/MC_acme_prod_eastus2/providers/Microsoft.Compute/disks/pvc-1"

// check that the AWS playbook copies each EBS snapshot to another region, encrypted with a key there when the volume or its class is, and creates the volume from the copy
func TestEBSRegionCopy(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}},
	}
	s = withVolume(s, "gp3", "ebs.csi.aws.com", `{"type":"gp3"}`, "ebs.csi.aws.com", "vol-0abc", "us-east-2a")
	s.Inventory.Volumes[0].Aws = &snapshotv1alpha1.AwsVolume{VolumeType: "gp3", Iops: 4000, Throughput: 250, Encrypted: true,
		KmsKeyId: "arn:aws:kms:us-east-2:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab", AvailabilityZone: "us-east-2a"}
	// a volume without aws details whose class asks for encryption, and one that isnt encrypted
	s = withVolume(s, "secure", "ebs.csi.aws.com", `{"encrypted":"true"}`, "ebs.csi.aws.com", "vol-0def", "us-east-2b")
	s.Inventory.Volumes[1].Claim = "data-db-1"
	s.Inventory.Volumes = append(s.Inventory.Volumes, &snapshotv1alpha1.Volume{Namespace: "shop", Claim: "cache", StorageClass: "gp3",
		Driver: "ebs.csi.aws.com", VolumeHandle: "vol-0fed", Aws: &snapshotv1alpha1.AwsVolume{VolumeType: "gp2"}})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	aws := readFile(t, ClusterDir(dir, "prod"), "platform/aws/RESTORE.md")
	// checking the AWS playbook has each line
	for _, want := range []string{
		"DST_REGION='<target-region>'\nDST_KMS_KEY='<target-region-kms-key>'",
		`aws ec2 wait snapshot-completed --region "$REGION" --snapshot-ids "$(cat restore/volumes/shop/data-db-0.snapshot)"`,
		`SNAP=$(aws ec2 copy-snapshot --source-region "$REGION" --source-snapshot-id "$(cat restore/volumes/shop/data-db-0.snapshot)" --region "$DST_REGION" --description='setdrift restore shop/data-db-0' --encrypted --kms-key-id "$DST_KMS_KEY" --query SnapshotId --output text)`,
		`aws ec2 wait snapshot-completed --region "$DST_REGION" --snapshot-ids "$SNAP"`,
		`NEW=$(aws ec2 create-volume --region "$DST_REGION" --snapshot-id "$SNAP" --availability-zone='<target-zone>' --volume-type=gp3 --iops 4000 --throughput 250 --encrypted --query VolumeId --output text)`,
		`--description='setdrift restore shop/data-db-1' --encrypted --kms-key-id "$DST_KMS_KEY" --query`,
		`--description='setdrift restore shop/cache' --query SnapshotId`,
		`NEW=$(aws ec2 create-volume --region "$DST_REGION" --snapshot-id "$SNAP" --availability-zone='<target-zone>' --volume-type=gp2 --query VolumeId --output text)`,
		`OLD=vol-0fed NEW="$NEW" perl -pi -e '$n += s/^(\s*volumeHandle: )\Q$ENV{OLD}\E$/$1$ENV{NEW}/; END { die "volume handle not found in file\n" unless $n }' restore/volumes/shop/cache.yaml`,
		// the same-region copy keeps the source's own key
		`--volume-type=gp3 --iops 4000 --throughput 250 --encrypted --kms-key-id=arn:aws:kms:us-east-2:111122223333:key/1234abcd-12ab-34cd-56ef-1234567890ab --query VolumeId`,
	} {
		// checking if the line is missing from the AWS playbook
		if !strings.Contains(aws, want) {
			t.Errorf("AWS RESTORE.md lacks %q:\n%s", want, aws)
		}
	}
	// checking the cross-region copies never name the source region's key, KMS keys stay in their region
	if strings.Count(aws, "kms:us-east-2") != 1 {
		t.Errorf("AWS RESTORE.md names the source's KMS key other than once, in the same-region copy:\n%s", aws)
	}
}

// check that a class asking for encryption with its key in any case is read as encrypted, as the EBS driver reads it
// kubernetes-sigs/aws-ebs-csi-driver@v1.70.0 pkg/driver/controller.go:156 lowercases each parameter key before matching it, so Encrypted is encrypted
func TestEBSEncryptedKeyCase(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod", Platform: "eks"},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{ClusterName: "prod", Region: "us-east-2"}},
	}
	s = withVolume(s, "secure", "ebs.csi.aws.com", `{"type":"gp3","Encrypted":"true"}`, "ebs.csi.aws.com", "vol-0def", "us-east-2b")
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	aws := readFile(t, ClusterDir(dir, "prod"), "platform/aws/RESTORE.md")
	if !strings.Contains(aws, `--description='setdrift restore shop/data-db-0' --encrypted --kms-key-id "$DST_KMS_KEY"`) {
		t.Errorf("the copy isn't encrypted:\n%s", aws)
	}
}

// check that the AKS playbook snapshots each Azure disk incrementally, copies the snapshot to another region, and creates the copy in the new node resource group
func TestAKSDiskCopy(t *testing.T) {
	s := withVolume(aksSnapshot(nil), "managed-premium", "disk.csi.azure.com", `{"skuName":"Premium_ZRS"}`, "disk.csi.azure.com", azureHandle, "eastus2-1")
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	generic := readFile(t, root, "RESTORE.md")
	aks := readFile(t, root, "platform/azure/aks/RESTORE.md")
	// checking if the generic RESTORE.md has az commands or doesnt point to the AKS ones, if so the disk steps landed in the wrong file
	if strings.Contains(generic, "az snapshot") || !strings.Contains(generic, "On AKS, platform/azure/aks/RESTORE.md copies the Azure disks") {
		t.Errorf("generic RESTORE.md has the disk commands, or doesn't point to them:\n%s", generic)
	}
	// checking the generic RESTORE.md keeps the other-platform path
	if !strings.Contains(generic, "Velero (a file system backup with Kopia)") {
		t.Errorf("generic RESTORE.md lacks the other-platform path:\n%s", generic)
	}
	// checking the AKS playbook has each line
	for _, want := range []string{
		"Azure disks", "SNAP_RG='<snapshot-resource-group>'",
		"az snapshot create --resource-group \"$SNAP_RG\" --name setdrift-shop-data-db-0 --source=" + azureHandle + " --incremental true --location=eastus2 --query id --output tsv > restore/volumes/shop/data-db-0.snapshot",
		"DST_LOCATION='<target-region>'",
		`SNAP=$(az snapshot create --resource-group "$SNAP_RG" --name setdrift-shop-data-db-0-copy --location "$DST_LOCATION" --source "$(cat restore/volumes/shop/data-db-0.snapshot)" --incremental true --copy-start true --query id --output tsv)`,
		"az snapshot wait --ids \"$SNAP\" --custom 'completionPercent==`100`'",
		`echo "$SNAP" > restore/volumes/shop/data-db-0.snapshot`,
		`DST_DISK_RG=$(az aks show -g "$DST_RG" -n "$DST_CLUSTER" --query nodeResourceGroup -o tsv)`,
		`NEW=$(az disk create --resource-group "$DST_DISK_RG" --name setdrift-shop-data-db-0 --source "$SNAP" --zone 1 --sku=Premium_ZRS --query id --output tsv)`,
		`OLD=` + azureHandle + ` NEW="$NEW" perl -pi -e`,
	} {
		// checking if the line is missing from the AKS playbook
		if !strings.Contains(aks, want) {
			t.Errorf("AKS RESTORE.md lacks %q:\n%s", want, aks)
		}
	}
}

// check that the GKE playbook snapshots each persistent disk and creates the copy from the global snapshot, zonal or regional like the source
func TestGKEDiskCopy(t *testing.T) {
	s := withVolume(gkeSnapshot(nil), "fast", "pd.csi.storage.gke.io", `{"type":"pd-ssd"}`, "pd.csi.storage.gke.io",
		"projects/example-project/zones/us-central1-a/disks/pvc-1", "us-central1-a")
	s.Inventory.Volumes = append(s.Inventory.Volumes, &snapshotv1alpha1.Volume{Namespace: "shop", Claim: "data-db-1", PersistentVolume: "pvc-2", StorageClass: "fast",
		Capacity: "10Gi", Driver: "pd.csi.storage.gke.io", VolumeHandle: "projects/example-project/regions/us-central1/disks/pvc-2", ReclaimPolicy: "Retain"})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	root := ClusterDir(dir, "prod")
	generic := readFile(t, root, "RESTORE.md")
	gke := readFile(t, root, "platform/gcp/gke/RESTORE.md")
	// checking if the generic RESTORE.md has gcloud commands or doesnt point to the GKE ones, if so the disk steps landed in the wrong file
	if strings.Contains(generic, "gcloud compute") || !strings.Contains(generic, "On GKE, platform/gcp/gke/RESTORE.md copies the persistent disks") {
		t.Errorf("generic RESTORE.md has the disk commands, or doesn't point to them:\n%s", generic)
	}
	// checking the GKE playbook has each line
	for _, want := range []string{
		"Persistent disks",
		"gcloud compute snapshots create setdrift-shop-data-db-0 --project=example-project --source-disk=pvc-1 --source-disk-zone=us-central1-a",
		"gcloud compute snapshots create setdrift-shop-data-db-1 --project=example-project --source-disk=pvc-2 --source-disk-region=us-central1",
		`gcloud compute disks create setdrift-shop-data-db-0 --project="$DST_PROJECT" --zone=us-central1-a --source-snapshot=projects/example-project/global/snapshots/setdrift-shop-data-db-0 --type=pd-ssd`,
		`NEW=projects/"$DST_PROJECT"/zones/us-central1-a/disks/setdrift-shop-data-db-0`,
		`gcloud compute disks create setdrift-shop-data-db-1 --project="$DST_PROJECT" --region=us-central1 --replica-zones='<zone-1>,<zone-2>' --source-snapshot=projects/example-project/global/snapshots/setdrift-shop-data-db-1 --type=pd-ssd`,
		`NEW=projects/"$DST_PROJECT"/regions/us-central1/disks/setdrift-shop-data-db-1`,
		`OLD=projects/example-project/zones/us-central1-a/disks/pvc-1 NEW="$NEW" perl -pi -e`,
	} {
		// checking if the line is missing from the GKE playbook
		if !strings.Contains(gke, want) {
			t.Errorf("GKE RESTORE.md lacks %q:\n%s", want, gke)
		}
	}
	// checking the GKE playbook doesnt set the target project again, its in the playbook's variables
	if strings.Count(gke, "DST_PROJECT=") != 1 {
		t.Errorf("GKE RESTORE.md sets DST_PROJECT other than once:\n%s", gke)
	}
}

// check that on an unknown platform the disk commands go in RESTORE.md itself, with the variables the platform playbooks would set
func TestDiskCopyWithoutPlaybook(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{
		Cluster:   &snapshotv1alpha1.Cluster{Name: "prod"},
		Producer:  &snapshotv1alpha1.Producer{Version: "test"},
		Inventory: &snapshotv1alpha1.Inventory{},
	}
	s = withVolume(s, "standard", "pd.csi.storage.gke.io", `{}`, "pd.csi.storage.gke.io", "projects/example-project/zones/us-central1-a/disks/pvc-1", "us-central1-a")
	s.Inventory.Volumes = append(s.Inventory.Volumes, &snapshotv1alpha1.Volume{Namespace: "shop", Claim: "logs", StorageClass: "standard",
		Driver: "disk.csi.azure.com", VolumeHandle: azureHandle, Zone: "eastus2-0"})
	dir := t.TempDir()
	if err := (Emitter{}).Emit(s, dir); err != nil {
		t.Fatal(err)
	}
	md := readFile(t, ClusterDir(dir, "prod"), "RESTORE.md")
	// checking RESTORE.md has each line
	for _, want := range []string{
		"DST_PROJECT='<target-project-id>'", "DST_DISK_RG='<target-node-resource-group>'",
		`gcloud compute disks create setdrift-shop-data-db-0 --project="$DST_PROJECT" --zone=us-central1-a --source-snapshot=projects/example-project/global/snapshots/setdrift-shop-data-db-0` + "\n",
		`NEW=$(az disk create --resource-group "$DST_DISK_RG" --name setdrift-shop-logs --source "$SNAP" --query id --output tsv)`,
	} {
		// checking if the line is missing from RESTORE.md
		if !strings.Contains(md, want) {
			t.Errorf("RESTORE.md lacks %q:\n%s", want, md)
		}
	}
	// checking the class without a type adds no --type, so gcloud's default applies
	if strings.Contains(md, "--type=") {
		t.Errorf("RESTORE.md sets a disk type the class doesn't name:\n%s", md)
	}
}

// check the disk name the commands use keeps only what Azure and Compute Engine names allow
func TestDiskName(t *testing.T) {
	for _, c := range []struct{ ns, claim, want string }{
		{"shop", "data-db-0", "setdrift-shop-data-db-0"},
		{"Shop", "data.db_0", "setdrift-shop-data-db-0-" + shortHash("Shop/data.db_0")},
		{"shop", strings.Repeat("a", 80), "setdrift-shop-" + strings.Repeat("a", 40) + "-" + shortHash("shop/"+strings.Repeat("a", 80))},
		{"shop", strings.Repeat("a", 39) + "-" + strings.Repeat("b", 20), "setdrift-shop-" + strings.Repeat("a", 39) + "-" + shortHash("shop/"+strings.Repeat("a", 39)+"-"+strings.Repeat("b", 20))},
		{"shop", strings.Repeat("a", 40) + "-xyz-" + strings.Repeat("b", 9), "setdrift-shop-" + strings.Repeat("a", 40) + "-" + shortHash("shop/"+strings.Repeat("a", 40)+"-xyz-"+strings.Repeat("b", 9))},
	} {
		// checking if the name differs from the expected one
		if got, _ := diskName(&snapshotv1alpha1.Volume{Namespace: c.ns, Claim: c.claim}); got != c.want {
			t.Errorf("diskName(%s/%s) = %q, want %q", c.ns, c.claim, got, c.want)
		}
	}
	// two claims of one StatefulSet that differ only past the cut get two names
	long := "datadir-mongodb-replicaset-payments-"
	a, _ := diskName(&snapshotv1alpha1.Volume{Namespace: "production-payments", Claim: long + "0"})
	b, _ := diskName(&snapshotv1alpha1.Volume{Namespace: "production-payments", Claim: long + "1"})
	if a == b || len(a) > 63 || len(b) > 63 {
		t.Errorf("diskName gave %q and %q, want two names of at most 63", a, b)
	}
}

// check that claims sanitizing would give one disk name, data.db and data-db, or a namespace and claim split at another hyphen, get two, so no copy's NEW points one claim's volume at another claim's disk
func TestDiskNamesUnique(t *testing.T) {
	gce := func(ns, claim, disk string) *snapshotv1alpha1.Volume {
		return &snapshotv1alpha1.Volume{Namespace: ns, Claim: claim, StorageClass: "standard", Driver: "pd.csi.storage.gke.io",
			VolumeHandle: "projects/example-project/zones/us-central1-a/disks/" + disk, Zone: "us-central1-a"}
	}
	s := gkeSnapshot(nil)
	s.Inventory.Volumes = []*snapshotv1alpha1.Volume{
		gce("shop", "data.db", "pvc-1"), gce("shop", "data-db", "pvc-2"),
		gce("shop-data", "db", "pvc-3"),
		// a claim named like another's hashed name
		gce("shop", "data-db-"+shortHash("shop/data.db"), "pvc-4"),
	}
	gke := emitPlaybooks(t, s, "platform/gcp/gke/RESTORE.md")
	var handles []string
	// collecting each NEW= line, one per volume
	for _, l := range strings.Split(gke, "\n") {
		if strings.HasPrefix(l, "NEW=") {
			handles = append(handles, l)
		}
	}
	if len(handles) != 4 {
		t.Fatalf("GKE RESTORE.md has %d NEW= lines, want 4:\n%s", len(handles), gke)
	}
	seen := map[string]bool{}
	// checking no two volumes get one disk
	for _, h := range handles {
		if seen[h] {
			t.Errorf("two volumes get the disk %s:\n%s", h, gke)
		}
		seen[h] = true
	}
	// checking the Azure names, a copied snapshot's -copy name is taken too
	vols := []*snapshotv1alpha1.Volume{{Namespace: "shop", Claim: "db"}, {Namespace: "shop", Claim: "db-copy"}, {Namespace: "shop", Claim: "data.db"}, {Namespace: "shop", Claim: "data-db"}}
	names := diskNames(vols, "-copy")
	taken := map[string]bool{}
	for _, v := range vols {
		for _, n := range []string{names[v], names[v] + "-copy"} {
			if taken[n] {
				t.Errorf("Azure name %s is taken twice: %v", n, names)
			}
			taken[n] = true
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
