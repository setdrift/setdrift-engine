// checks the must-not list on each cloud: broad roles, writes, data reads, escalation and wildcards are refused, extra metadata reads only warn, and the agent's own S3 upload is allowed exactly

package cloudread

import (
	"os"
	"strings"
	"testing"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// allow gives back an Allow statement of a policy for the actions and resources given
func allow(policy string, resources []string, actions ...string) *snapshotv1alpha1.PolicyStatement {
	return &snapshotv1alpha1.PolicyStatement{Effect: "Allow", Policy: policy, Actions: actions, Resources: resources}
}

// role gives back the agent's role with the statements given
func role(sts ...*snapshotv1alpha1.PolicyStatement) *snapshotv1alpha1.IamRole {
	return &snapshotv1alpha1.IamRole{Arn: "arn:aws:iam::111122223333:role/sd-aws-cloudread-shop-role", Statements: sts}
}

// readPolicy is the read set as one statement, what the template grants
func readPolicy() *snapshotv1alpha1.PolicyStatement {
	st := allow("sd-cloudread", []string{"*"})
	st.Actions = append(st.Actions, awsReadsForTest()...)
	return st
}

// awsReadsForTest gives back the AWS read set
func awsReadsForTest() []string { return reads(AWS) }

// check each AWS case: refused, warned or clean
func TestCheckAWS(t *testing.T) {
	s3 := S3Allow{Bucket: "acme-snapshots", Prefix: "clusters/shop"}
	for _, c := range []struct {
		name    string
		role    *snapshotv1alpha1.IamRole
		s3      S3Allow
		refused string
		extra   []string
	}{
		{name: "the read set alone", role: role(readPolicy())},
		{name: "ReadOnlyAccess", role: role(readPolicy(), allow("ReadOnlyAccess", []string{"*"}, "s3:ListBucket")), refused: "managed policy ReadOnlyAccess"},
		{name: "SecurityAudit", role: role(allow("SecurityAudit", []string{"*"}, "iam:GetRole")), refused: "managed policy SecurityAudit"},
		{name: "AdministratorAccess", role: role(allow("AdministratorAccess", []string{"*"}, "*")), refused: "AdministratorAccess"},
		{name: "a service wildcard", role: role(allow("p", []string{"*"}, "iam:Get*")), refused: "iam:Get*, a wildcard"},
		{name: "everything but", role: role(&snapshotv1alpha1.PolicyStatement{Effect: "Allow", Policy: "p", NotActions: []string{"iam:*"}}), refused: "NotAction"},
		{name: "a secret value", role: role(allow("p", []string{"*"}, "secretsmanager:GetSecretValue")), refused: "reads a secret value or data"},
		{name: "a parameter", role: role(allow("p", []string{"*"}, "ssm:GetParametersByPath")), refused: "reads a secret value or data"},
		{name: "an object", role: role(allow("p", []string{"*"}, "s3:GetObjectVersion")), refused: "reads a secret value or data"},
		{name: "PassRole", role: role(allow("p", []string{"*"}, "iam:PassRole")), refused: "writes, deletes or grants access"},
		{name: "AssumeRole", role: role(allow("p", []string{"*"}, "sts:AssumeRole")), refused: "writes, deletes or grants access"},
		{name: "a delete", role: role(allow("p", []string{"*"}, "eks:DeleteCluster")), refused: "writes, deletes or grants access"},
		{name: "attaching a policy", role: role(allow("p", []string{"*"}, "iam:AttachRolePolicy")), refused: "writes, deletes or grants access"},
		{name: "a harmless extra read warns", role: role(readPolicy(), allow("p", []string{"*"}, "ec2:DescribeInstances")), extra: []string{"ec2:DescribeInstances"}},
		{name: "a deny is fine", role: role(readPolicy(), &snapshotv1alpha1.PolicyStatement{Effect: "Deny", Actions: []string{"*"}})},
		{name: "its own upload", s3: s3, role: role(readPolicy(), allow("p", []string{"arn:aws:s3:::acme-snapshots/clusters/shop/*"}, "s3:PutObject"))},
		{name: "its own upload, prefix star", s3: s3, role: role(allow("p", []string{"arn:aws:s3:::acme-snapshots/clusters/shop*"}, "s3:PutObject"))},
		{name: "upload to another bucket", s3: s3, role: role(allow("p", []string{"arn:aws:s3:::acme-other/clusters/shop/*"}, "s3:PutObject")), refused: "s3:PutObject"},
		{name: "upload to another prefix", s3: s3, role: role(allow("p", []string{"arn:aws:s3:::acme-snapshots/*"}, "s3:PutObject")), refused: "s3:PutObject"},
		{name: "upload anywhere", s3: s3, role: role(allow("p", []string{"*"}, "s3:PutObject")), refused: "s3:PutObject"},
		{name: "upload with no S3 destination", role: role(allow("p", []string{"arn:aws:s3:::acme-snapshots/clusters/shop/*"}, "s3:PutObject")), refused: "s3:PutObject"},
		{name: "another S3 write on its path", s3: s3, role: role(allow("p", []string{"arn:aws:s3:::acme-snapshots/clusters/shop/*"}, "s3:DeleteObject")), refused: "s3:DeleteObject"},
		{name: "upload beside another resource", s3: s3, role: role(allow("p", []string{"arn:aws:s3:::acme-snapshots/clusters/shop/*", "arn:aws:s3:::acme-other/*"}, "s3:PutObject")), refused: "s3:PutObject"},
	} {
		acc := CheckAWS(c.role, c.s3)
		got := strings.Join(acc.Refused, "; ")
		switch {
		case c.refused == "" && len(acc.Refused) > 0:
			t.Errorf("%s: refused %s", c.name, got)
		case c.refused != "" && !strings.Contains(got, c.refused):
			t.Errorf("%s: refused %q, want %q", c.name, got, c.refused)
		case c.refused == "" && strings.Join(acc.Extra, ",") != strings.Join(c.extra, ","):
			t.Errorf("%s: extra %v, want %v", c.name, acc.Extra, c.extra)
		}
		if acc.Unchecked == "" {
			t.Errorf("%s: the resource policies the check can't see aren't named", c.name)
		}
	}
}

// check each Azure case
func TestCheckAzure(t *testing.T) {
	custom := &snapshotv1alpha1.RoleAssignment{Role: "sd-azure-cloudread-role", Scope: "/subscriptions/x", Actions: reads(Azure)}
	for _, c := range []struct {
		name    string
		ra      *snapshotv1alpha1.RoleAssignment
		refused string
		extra   string
	}{
		{name: "the custom role", ra: custom},
		{name: "Reader", ra: &snapshotv1alpha1.RoleAssignment{Role: "Reader", Scope: "/subscriptions/x", Actions: []string{"*/read"}}, refused: "the role Reader"},
		{name: "Contributor", ra: &snapshotv1alpha1.RoleAssignment{Role: "Contributor", Scope: "/subscriptions/x", Actions: []string{"*"}}, refused: "Contributor"},
		{name: "Owner", ra: &snapshotv1alpha1.RoleAssignment{Role: "Owner", Scope: "/subscriptions/x"}, refused: "Owner"},
		{name: "data actions", ra: &snapshotv1alpha1.RoleAssignment{Role: "r", DataActions: []string{"Microsoft.KeyVault/vaults/secrets/getSecret/action"}}, refused: "data actions"},
		{name: "listKeys", ra: &snapshotv1alpha1.RoleAssignment{Role: "r", Actions: []string{"Microsoft.Storage/storageAccounts/listKeys/action"}}, refused: "listKeys/action"},
		{name: "role assignment write", ra: &snapshotv1alpha1.RoleAssignment{Role: "r", Actions: []string{"Microsoft.Authorization/roleAssignments/write"}}, refused: "roleAssignments/write"},
		{name: "a read wildcard", ra: &snapshotv1alpha1.RoleAssignment{Role: "r", Actions: []string{"Microsoft.Compute/*/read"}}, refused: "a wildcard"},
		{name: "an extra read", ra: &snapshotv1alpha1.RoleAssignment{Role: "r", Actions: []string{"Microsoft.Network/virtualNetworks/read"}}, extra: "Microsoft.Network/virtualNetworks/read"},
	} {
		acc := CheckAzure([]*snapshotv1alpha1.RoleAssignment{c.ra}, "00000000-0000-0000-0000-000000000000")
		got := strings.Join(acc.Refused, "; ")
		switch {
		case c.refused == "" && len(acc.Refused) > 0:
			t.Errorf("%s: refused %s", c.name, got)
		case c.refused != "" && !strings.Contains(got, c.refused):
			t.Errorf("%s: refused %q, want %q", c.name, got, c.refused)
		case c.refused == "" && strings.Join(acc.Extra, ",") != c.extra:
			t.Errorf("%s: extra %v, want %v", c.name, acc.Extra, c.extra)
		}
		if c.refused != "" && !strings.Contains(got, "az role assignment delete") {
			t.Errorf("%s: no remove command in %q", c.name, got)
		}
	}
}

// check each Google Cloud case
func TestCheckGCP(t *testing.T) {
	perms := map[string][]string{
		"projects/example-project/roles/sd_gcp_cloudread_role": reads(GCP),
		"roles/storage.objectViewer":                           {"storage.objects.get", "storage.objects.list"},
		"roles/iam.serviceAccountTokenCreator":                 {"iam.serviceAccounts.getAccessToken", "iam.serviceAccounts.signBlob"},
		"roles/iam.securityAdmin":                              {"resourcemanager.projects.setIamPolicy"},
		"roles/container.viewer":                               {"container.clusters.get", "container.pods.list"},
		"roles/x":                                              {"container.clusters.getCredentials"},
		"roles/y":                                              {"container.*.get"},
	}
	for _, c := range []struct {
		name      string
		bound     []string
		refused   string
		extra     string
		unchecked bool
	}{
		{name: "the custom role", bound: []string{"projects/example-project/roles/sd_gcp_cloudread_role"}},
		{name: "viewer", bound: []string{"roles/viewer"}, refused: "basic role roles/viewer"},
		{name: "editor", bound: []string{"roles/editor"}, refused: "roles/editor"},
		{name: "object reads", bound: []string{"roles/storage.objectViewer"}, refused: "storage.objects.get"},
		{name: "token creator", bound: []string{"roles/iam.serviceAccountTokenCreator"}, refused: "getAccessToken"},
		{name: "set IAM policy", bound: []string{"roles/iam.securityAdmin"}, refused: "setIamPolicy"},
		{name: "cluster credentials", bound: []string{"roles/x"}, refused: "getCredentials"},
		{name: "a wildcard", bound: []string{"roles/y"}, refused: "container.*.get, a wildcard"},
		{name: "extra metadata", bound: []string{"roles/container.viewer"}, extra: "container.pods.list"},
		{name: "a role it couldn't read", bound: []string{"roles/unknown"}, unchecked: true},
	} {
		acc := CheckGCP(c.bound, perms, "example-project", "principal://x")
		got := strings.Join(acc.Refused, "; ")
		switch {
		case c.refused == "" && len(acc.Refused) > 0:
			t.Errorf("%s: refused %s", c.name, got)
		case c.refused != "" && !strings.Contains(got, c.refused):
			t.Errorf("%s: refused %q, want %q", c.name, got, c.refused)
		case c.refused == "" && strings.Join(acc.Extra, ",") != c.extra:
			t.Errorf("%s: extra %v, want %v", c.name, acc.Extra, c.extra)
		case c.unchecked != (acc.Unchecked != ""):
			t.Errorf("%s: unchecked %q", c.name, acc.Unchecked)
		}
		if c.refused != "" && !strings.Contains(got, "gcloud projects remove-iam-policy-binding example-project") {
			t.Errorf("%s: no remove command in %q", c.name, got)
		}
	}
}

// check that the documented S3 permission is the one the allowlist allows, so the docs never name a permission the check refuses
func TestDocumentedS3PermissionAllowed(t *testing.T) {
	b := mustRead(t, "../../docs/agent/index.md")
	if !strings.Contains(b, "the agent needs only `s3:PutObject` on them") {
		t.Fatal("docs/agent/index.md no longer names s3:PutObject alone; update S3Allow and this test in the same change")
	}
	s3 := S3Allow{Bucket: "acme-snapshots", Prefix: "clusters/shop"}
	if acc := CheckAWS(role(allow("p", s3.resources(), "s3:PutObject")), s3); len(acc.Refused) > 0 || len(acc.Extra) > 0 {
		t.Errorf("the documented upload is refused or warned: %+v", acc)
	}
}

// mustRead reads a file for a test
func mustRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
