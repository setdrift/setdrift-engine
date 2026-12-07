// tests the identity report, from each cloud's inventory, in words, and mapped to the other clouds

package identity

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/capability"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

const role = "arn:aws:iam::111122223333:role/orders-prod"

func awsSnapshot() *snapshotv1alpha1.Snapshot {
	return &snapshotv1alpha1.Snapshot{
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "orders",
			ManifestJson: `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":"` + role + `"}}}`}},
		Inventory: &snapshotv1alpha1.Inventory{Aws: &snapshotv1alpha1.AwsInventory{
			PodIdentityAssociations: []*snapshotv1alpha1.PodIdentityAssociation{{Namespace: "shop", ServiceAccount: "cart", RoleArn: role}},
			IamRoles: []*snapshotv1alpha1.IamRole{{Arn: role, Statements: []*snapshotv1alpha1.PolicyStatement{
				{Effect: "Allow", Actions: []string{"s3:GetObject", "s3:ListBucket", "s3:PutObjectAcl"}, Resources: []string{"arn:aws:s3:::acme-orders", "arn:aws:s3:::acme-orders/*"}, Policy: "orders-s3"},
				{Effect: "Allow", Actions: []string{"secretsmanager:GetSecretValue"}, Resources: []string{"*"}, Condition: `{"StringEquals":{"aws:ResourceTag/team":"shop"}}`, Policy: "secrets"},
			}}}}},
	}
}

// check that an AWS role's statements make a report for each ServiceAccount using it, by IRSA or Pod Identity, and read in plain words
func TestFromAWS(t *testing.T) {
	rs := FromSnapshot(awsSnapshot())
	if len(rs) != 2 || rs[0].ServiceAccount != "shop/cart" || rs[1].ServiceAccount != "shop/orders" || rs[1].Identity != role || len(rs[1].Statements) != 2 {
		t.Fatalf("reports: %+v", rs)
	}
	lines := strings.Join(Lines(rs[1]), "\n")
	for _, want := range []string{
		"`shop/orders` uses role `orders-prod` to reach S3 with s3:GetObject, s3:ListBucket, s3:PutObjectAcl on `acme-orders`, `acme-orders/*` (orders-s3)",
		"`shop/orders` uses role `orders-prod` to reach Secrets Manager with secretsmanager:GetSecretValue on every resource (secrets), only when `{\"StringEquals\":{\"aws:ResourceTag/team\":\"shop\"}}`",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("lines lack %q:\n%s", want, lines)
		}
	}
	if rs[1].File() != "shop-orders.json" {
		t.Errorf("file %s", rs[1].File())
	}
}

// check that an Azure identity's role assignments and a Google service account's roles make reports, a direct grant to a namespace too
func TestFromAzureAndGCP(t *testing.T) {
	s := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{
		Azure: &snapshotv1alpha1.AzureInventory{ManagedIdentities: []*snapshotv1alpha1.ManagedIdentity{{Name: "orders", ServiceAccounts: []string{"shop/orders"},
			RoleAssignments: []*snapshotv1alpha1.RoleAssignment{{Role: "Storage Blob Data Reader", Scope: "/subscriptions/x/resourceGroups/acme/providers/Microsoft.Storage/storageAccounts/acmeorders",
				Actions: []string{"Microsoft.Storage/storageAccounts/blobServices/containers/read"}, DataActions: []string{"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"}}}}}},
		Gcp: &snapshotv1alpha1.GcpInventory{ProjectId: "example-project",
			GoogleServiceAccounts: []*snapshotv1alpha1.GoogleServiceAccount{{Email: "orders@example-project.iam.gserviceaccount.com", ServiceAccounts: []string{"web/orders", "web/spy"},
				WorkloadIdentityUsers: []string{"web/orders"}, ProjectRoles: []string{"roles/storage.objectViewer"}}},
			DirectGrants: []*snapshotv1alpha1.WorkloadGrant{{ServiceAccount: "web/*", Role: "roles/logging.logWriter (when prod only)"}},
			Roles: []*snapshotv1alpha1.GcpRole{{Name: "roles/storage.objectViewer", Permissions: []string{"storage.objects.get", "storage.objects.list"}},
				{Name: "roles/logging.logWriter", Permissions: []string{"logging.logEntries.create"}}}},
	}}
	rs := FromSnapshot(s)
	var got []string
	for _, r := range rs {
		got = append(got, r.ServiceAccount+" "+r.Cloud+" "+r.Identity)
	}
	if want := []string{"shop/orders azure orders", "web/* gcp direct", "web/orders gcp orders@example-project.iam.gserviceaccount.com"}; !slices.Equal(got, want) {
		t.Fatalf("reports %v, want %v (web/spy names the account but may not act as it)", got, want)
	}
	lines := strings.Join(append(append(Lines(rs[0]), Lines(rs[1])...), Lines(rs[2])...), "\n")
	for _, want := range []string{
		"`shop/orders` uses managed identity `orders` to reach Azure Storage with Microsoft.Storage/storageAccounts/blobServices/containers/read, Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read on `storageAccounts/acmeorders` (Storage Blob Data Reader)",
		"every ServiceAccount in `web`, granted directly, to reach Cloud Logging with logging.logEntries.create on `projects/example-project` (roles/logging.logWriter), only when prod only",
		"`web/orders` acts as `orders@example-project.iam.gserviceaccount.com` to reach Cloud Storage with storage.objects.get, storage.objects.list",
	} {
		if !strings.Contains(lines, want) {
			t.Errorf("lines lack %q:\n%s", want, lines)
		}
	}
	if rs[1].File() != "web-all.json" {
		t.Errorf("file %s", rs[1].File())
	}
}

// check what comes over from AWS to each cloud: the table's rows, without a condition, and the rest listed with why
func TestMap(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	r := FromSnapshot(awsSnapshot())[1]
	gcp := Map(r, GCP, m)
	var perms []string
	for _, g := range gcp.Grants {
		perms = append(perms, g.Permission+" "+strings.Join(g.Actions, ","))
	}
	if want := []string{"object-list storage.objects.list", "object-read storage.objects.get"}; !slices.Equal(perms, want) {
		t.Errorf("grants %v, want %v", perms, want)
	}
	var un []string
	for _, u := range gcp.Unmapped {
		un = append(un, u.Action)
	}
	if want := []string{"s3:PutObjectAcl", "secretsmanager:GetSecretValue"}; !slices.Equal(un, want) {
		t.Errorf("unmapped %v, want %v", un, want)
	}
	az := Map(r, Azure, m)
	if len(az.Grants) != 1 || az.Grants[0].Permission != "object-read" || !slices.ContainsFunc(az.Unmapped, func(u Unmapped) bool {
		return u.Action == "s3:ListBucket" && strings.Contains(u.Why, "Azure has no permission that grants only this")
	}) {
		t.Errorf("Azure: %+v", az)
	}
	b, err := az.Template()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"<the target's resource for acme-orders>"`) || !strings.Contains(string(b), `"Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read"`) {
		t.Errorf("Azure template:\n%s", b)
	}
}

// sources are reports with every shape a statement takes, wildcards, not-actions, denials and conditions, on each cloud
func sources() []Report {
	return []Report{
		{ServiceAccount: "shop/a", Cloud: AWS, Identity: role, Statements: []Statement{
			{Effect: "Allow", Actions: []string{"s3:*"}, Resources: []string{"*"}},
			{Effect: "Deny", Actions: []string{"s3:DeleteObject"}, Resources: []string{"*"}},
			{Effect: "Allow", Actions: []string{"kms:Decrypt"}, Resources: []string{"*"}, Condition: `{"Bool":{"aws:SecureTransport":"true"}}`}}},
		{ServiceAccount: "shop/b", Cloud: AWS, Identity: role, Statements: []Statement{
			{Effect: "Allow", NotActions: []string{"secretsmanager:*", "kms:*"}, Resources: []string{"*"}}}},
		{ServiceAccount: "shop/c", Cloud: AWS, Identity: role, Statements: []Statement{
			{Effect: "Allow", Actions: []string{"S3:getobject", "secretsmanager:Get*"}, Resources: []string{"*"}}}},
		{ServiceAccount: "shop/d", Cloud: Azure, Identity: "d", Statements: []Statement{
			{Effect: "Allow", Actions: []string{"*"}, NotActions: []string{"Microsoft.Storage/*/delete"}, Resources: []string{"/subscriptions/x"}},
			{Effect: "Allow", Actions: []string{"Microsoft.KeyVault/vaults/secrets/getSecret/action"}, Resources: []string{"/subscriptions/x/resourceGroups/acme"}}}},
		{ServiceAccount: "shop/e", Cloud: GCP, Identity: "e", Statements: []Statement{
			{Effect: "Allow", Actions: []string{"storage.objects.list", "storage.objects.get", "pubsub.topics.publish"}, Resources: []string{"projects/example-project"}},
			{Effect: "Allow", Actions: []string{"cloudkms.cryptoKeyVersions.useToDecrypt"}, Resources: []string{"projects/example-project"}, Condition: "prod only"}}},
	}
}

// granted gives back the table's rows a report grants without conditions, worked out the plain way: an allow names one of the row's actions, or grants all but some, and nothing denies it
func granted(m *capability.Map, r Report) map[string]bool {
	out := map[string]bool{}
	for _, p := range m.PermissionsOn(r.Cloud) {
		for _, a := range p.Actions(r.Cloud) {
			allow, deny := false, false
			for _, st := range r.Statements {
				hit := matches(st.Actions, a) || len(st.Actions) == 0 && len(st.NotActions) > 0 && !matches(st.NotActions, a)
				if st.Effect == "Deny" && hit {
					deny = true
				}
				if st.Effect == "Allow" && st.Condition == "" && hit && !matches(st.NotActions, a) {
					allow = true
				}
			}
			if allow && !deny {
				out[p.ID] = true
			}
		}
	}
	return out
}

// check that no template translate writes grants more than its source: every action in it is a row of the table the source grants without a condition
func TestTemplatesGrantNoMore(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range sources() {
		has := granted(m, r)
		for _, to := range []string{AWS, Azure, GCP} {
			if to == r.Cloud {
				continue
			}
			b, err := Map(r, to, m).Template()
			if err != nil {
				t.Fatal(err)
			}
			var tpl struct {
				Statement []struct {
					Action []string
				}
				DataActions         []string
				Actions             []string
				IncludedPermissions []string `json:"includedPermissions"`
			}
			if err := json.Unmarshal(b, &tpl); err != nil {
				t.Fatal(err)
			}
			actions := append(append(tpl.DataActions, tpl.Actions...), tpl.IncludedPermissions...)
			for _, st := range tpl.Statement {
				actions = append(actions, st.Action...)
			}
			for _, a := range actions {
				p := m.PermissionOf(to, a)
				if p == nil || !has[p.ID] {
					t.Errorf("%s to %s: the template grants %s, which the source doesn't grant without a condition:\n%s", r.ServiceAccount, to, a, b)
				}
			}
		}
	}
}

// check what the shapes above bring over, so the test above isnt passing on empty templates
func TestMapShapes(t *testing.T) {
	m, err := capability.Load()
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][]string{
		{"object-list", "object-read", "object-write"},                               // s3:* without the denied delete, and not the conditional decrypt
		{"object-delete", "object-list", "object-read", "object-write"},              // all but secrets and keys
		{"object-read", "secret-read"},                                               // any case, and a wildcard within a service
		{"key-decrypt", "key-encrypt", "object-read", "object-write", "secret-read"}, // * but deletes, and a secret read
		{"object-list", "object-read"},                                               // pubsub listed, the conditional decrypt too
	} {
		r := sources()[i]
		to := GCP
		if r.Cloud == GCP {
			to = AWS
		}
		var got []string
		for _, g := range Map(r, to, m).Grants {
			got = append(got, g.Permission)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s to %s: %v, want %v", r.ServiceAccount, to, got, want)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
