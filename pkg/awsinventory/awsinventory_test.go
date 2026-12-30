// tests the AWS inventory against fake EKS, IAM and EC2 clients, so no AWS account is needed

package awsinventory

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/smithy-go"
	"google.golang.org/protobuf/encoding/protojson"

	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// fakeEKS answers like a small EKS cluster, with access entries denied
type fakeEKS struct{ EKS }

// DescribeCluster gives back the prod cluster with its ARN, version and OIDC issuer
func (fakeEKS) DescribeCluster(context.Context, *eks.DescribeClusterInput, ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	return &eks.DescribeClusterOutput{Cluster: &ekstypes.Cluster{
		Arn: aws.String("arn:aws:eks:us-east-2:111122223333:cluster/prod"), Version: aws.String("1.37"),
		Identity: &ekstypes.Identity{Oidc: &ekstypes.OIDC{Issuer: aws.String("https://oidc.eks.us-east-2.amazonaws.com/id/OLD")}},
		ResourcesVpcConfig: &ekstypes.VpcConfigResponse{VpcId: aws.String("vpc-0abc"), SubnetIds: []string{"subnet-0a", "subnet-0gone"},
			ClusterSecurityGroupId: aws.String("sg-0cluster"), EndpointPublicAccess: true},
		KubernetesNetworkConfig: &ekstypes.KubernetesNetworkConfigResponse{ServiceIpv4Cidr: aws.String("172.20.0.0/16"), IpFamily: ekstypes.IpFamilyIpv4},
	}}, nil
}

// ListPodIdentityAssociations lists one association, for external-secrets
func (fakeEKS) ListPodIdentityAssociations(context.Context, *eks.ListPodIdentityAssociationsInput, ...func(*eks.Options)) (*eks.ListPodIdentityAssociationsOutput, error) {
	return &eks.ListPodIdentityAssociationsOutput{Associations: []ekstypes.PodIdentityAssociationSummary{
		{AssociationId: aws.String("a-1"), Namespace: aws.String("external-secrets"), ServiceAccount: aws.String("external-secrets")}}}, nil
}

// DescribePodIdentityAssociation gives the association the eso role
func (fakeEKS) DescribePodIdentityAssociation(context.Context, *eks.DescribePodIdentityAssociationInput, ...func(*eks.Options)) (*eks.DescribePodIdentityAssociationOutput, error) {
	return &eks.DescribePodIdentityAssociationOutput{Association: &ekstypes.PodIdentityAssociation{RoleArn: aws.String("arn:aws:iam::111122223333:role/eso")}}, nil
}

// ListAccessEntries is denied, to check a failed call is recorded
func (fakeEKS) ListAccessEntries(context.Context, *eks.ListAccessEntriesInput, ...func(*eks.Options)) (*eks.ListAccessEntriesOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "not allowed"}
}

// ListAssociatedAccessPolicies gives back two pages, view then edit
func (fakeEKS) ListAssociatedAccessPolicies(_ context.Context, in *eks.ListAssociatedAccessPoliciesInput, _ ...func(*eks.Options)) (*eks.ListAssociatedAccessPoliciesOutput, error) {
	// checking if this is the first page, if so it gives view and a token for the second
	if in.NextToken == nil {
		return &eks.ListAssociatedAccessPoliciesOutput{NextToken: aws.String("2"),
			AssociatedAccessPolicies: []ekstypes.AssociatedAccessPolicy{{PolicyArn: aws.String("view")}}}, nil
	}
	return &eks.ListAssociatedAccessPoliciesOutput{AssociatedAccessPolicies: []ekstypes.AssociatedAccessPolicy{{PolicyArn: aws.String("edit")}}}, nil
}

// ListAddons lists the metrics-server add-on
func (fakeEKS) ListAddons(context.Context, *eks.ListAddonsInput, ...func(*eks.Options)) (*eks.ListAddonsOutput, error) {
	return &eks.ListAddonsOutput{Addons: []string{"metrics-server"}}, nil
}

// DescribeAddon gives the add-on configuration values that hold an API key
func (fakeEKS) DescribeAddon(context.Context, *eks.DescribeAddonInput, ...func(*eks.Options)) (*eks.DescribeAddonOutput, error) {
	return &eks.DescribeAddonOutput{Addon: &ekstypes.Addon{AddonVersion: aws.String("v0.9.0-eksbuild.14"),
		ConfigurationValues: aws.String("replicas: 2\nagent:\n  apiKey: 0123456789abcdef0123456789abcdef\n")}}, nil
}

// entriesEKS is fakeEKS listing one access entry, so its policies are read
type entriesEKS struct{ fakeEKS }

// ListAccessEntries lists the admin role's entry
func (entriesEKS) ListAccessEntries(context.Context, *eks.ListAccessEntriesInput, ...func(*eks.Options)) (*eks.ListAccessEntriesOutput, error) {
	return &eks.ListAccessEntriesOutput{AccessEntries: []string{"arn:aws:iam::111122223333:role/admin"}}, nil
}

// DescribeAccessEntry describes the entry as STANDARD
func (entriesEKS) DescribeAccessEntry(context.Context, *eks.DescribeAccessEntryInput, ...func(*eks.Options)) (*eks.DescribeAccessEntryOutput, error) {
	return &eks.DescribeAccessEntryOutput{AccessEntry: &ekstypes.AccessEntry{Type: aws.String("STANDARD")}}, nil
}

// fakeIAM answers GetRole with a trust policy for IRSA, or for Pod Identity for the eso role
// every role has the managed policy s3-read attached, and eso an inline policy too
type fakeIAM struct{}

// ListAttachedRolePolicies gives every role the managed policy s3-read
func (fakeIAM) ListAttachedRolePolicies(_ context.Context, _ *iam.ListAttachedRolePoliciesInput, _ ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	return &iam.ListAttachedRolePoliciesOutput{AttachedPolicies: []iamtypes.AttachedPolicy{
		{PolicyArn: aws.String("arn:aws:iam::111122223333:policy/s3-read"), PolicyName: aws.String("s3-read")}}}, nil
}

// GetPolicy gives back the policy with v2 as its default version
func (fakeIAM) GetPolicy(_ context.Context, in *iam.GetPolicyInput, _ ...func(*iam.Options)) (*iam.GetPolicyOutput, error) {
	return &iam.GetPolicyOutput{Policy: &iamtypes.Policy{Arn: in.PolicyArn, DefaultVersionId: aws.String("v2")}}, nil
}

// GetPolicyVersion gives back s3-read's URL-encoded document for v2, and fails for any other version
func (fakeIAM) GetPolicyVersion(_ context.Context, in *iam.GetPolicyVersionInput, _ ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error) {
	// checking if the version asked for isnt the default, if so it fails so the test catches reading the wrong one
	if aws.ToString(in.VersionId) != "v2" {
		return nil, errors.New("not the default version")
	}
	doc := `{"Version":"2012-10-17","Statement":{"Effect":"Allow","Action":["s3:ListBucket","s3:GetObject"],"Resource":["arn:aws:s3:::acme-orders","arn:aws:s3:::acme-orders/*"]}}`
	return &iam.GetPolicyVersionOutput{PolicyVersion: &iamtypes.PolicyVersion{Document: aws.String(url.QueryEscape(doc))}}, nil
}

// ListRolePolicies gives eso the inline policy secrets, and other roles none
func (fakeIAM) ListRolePolicies(_ context.Context, in *iam.ListRolePoliciesInput, _ ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	// checking if this is the eso role, if so it has the inline policy
	if aws.ToString(in.RoleName) == "eso" {
		return &iam.ListRolePoliciesOutput{PolicyNames: []string{"secrets"}}, nil
	}
	return &iam.ListRolePoliciesOutput{}, nil
}

// GetRolePolicy gives back the URL-encoded inline policy, one statement with a condition
func (fakeIAM) GetRolePolicy(_ context.Context, _ *iam.GetRolePolicyInput, _ ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error) {
	doc := `{"Statement":[{"Effect":"Allow","Action":"secretsmanager:GetSecretValue","Resource":"*","Condition":{"StringEquals":{"aws:ResourceTag/team":"shop"}}}]}`
	return &iam.GetRolePolicyOutput{PolicyDocument: aws.String(url.QueryEscape(doc))}, nil
}

// GetRole gives back the role's URL-encoded trust policy, as IAM does
func (fakeIAM) GetRole(_ context.Context, in *iam.GetRoleInput, _ ...func(*iam.Options)) (*iam.GetRoleOutput, error) {
	doc := `{"Statement":[{"Principal":{"Federated":"arn:aws:iam::111122223333:oidc-provider/oidc.eks.us-east-2.amazonaws.com/id/OLD"}}]}`
	// checking if this is the eso role, if so it trusts Pod Identity instead
	if aws.ToString(in.RoleName) == "eso" {
		doc = `{"Statement":[{"Principal":{"Service":["pods.eks.amazonaws.com"]}}]}`
	}
	return &iam.GetRoleOutput{Role: &iamtypes.Role{AssumeRolePolicyDocument: aws.String(url.QueryEscape(doc))}}, nil
}

// fakeEC2 knows only volume vol-0123456789abcdef0
type fakeEC2 struct{}

// volumeNotFound is EC2's error for a volume that doesnt exist
var volumeNotFound = &smithy.GenericAPIError{Code: "InvalidVolume.NotFound", Message: "not found"}

// DescribeVolumes fails like EC2 for a batch or any other volume, and describes the one it knows
func (fakeEC2) DescribeVolumes(_ context.Context, in *ec2.DescribeVolumesInput, _ ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	// checking if its a batch or a volume other than the known one, if so it fails as not found
	if len(in.VolumeIds) > 1 || in.VolumeIds[0] != "vol-0123456789abcdef0" {
		return nil, volumeNotFound
	}
	return &ec2.DescribeVolumesOutput{Volumes: []ec2types.Volume{{VolumeId: aws.String("vol-0123456789abcdef0"), VolumeType: ec2types.VolumeTypeGp3,
		Size: aws.Int32(10), Iops: aws.Int32(3000), Throughput: aws.Int32(125), Encrypted: aws.Bool(true), AvailabilityZone: aws.String("us-east-2a")}}}, nil
}

// DescribeSubnets fails like EC2 when any subnet asked for is unknown, and describes subnet-0a
func (fakeEC2) DescribeSubnets(_ context.Context, in *ec2.DescribeSubnetsInput, _ ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	// checking if its a batch or a subnet other than subnet-0a, if so it fails as not found
	if len(in.SubnetIds) != 1 || in.SubnetIds[0] != "subnet-0a" {
		return nil, &smithy.GenericAPIError{Code: "InvalidSubnetID.NotFound", Message: "not found"}
	}
	return &ec2.DescribeSubnetsOutput{Subnets: []ec2types.Subnet{{SubnetId: aws.String("subnet-0a"), CidrBlock: aws.String("10.0.0.0/19"),
		AvailabilityZone: aws.String("us-east-2a"), AvailableIpAddressCount: aws.Int32(8000)}}}, nil
}

// DescribeVpcs describes vpc-0abc with two IPv4 ranges
func (fakeEC2) DescribeVpcs(context.Context, *ec2.DescribeVpcsInput, ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	return &ec2.DescribeVpcsOutput{Vpcs: []ec2types.Vpc{{VpcId: aws.String("vpc-0abc"), CidrBlockAssociationSet: []ec2types.VpcCidrBlockAssociation{
		{CidrBlock: aws.String("10.0.0.0/16")}, {CidrBlock: aws.String("100.64.0.0/16")}}}}}, nil
}

// check that the profile gets the cluster's VPC, its ranges and each subnet's range from EC2, and that an unknown subnet is recorded without losing the others
func TestCollectNetwork(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}}
	if err := Collect(context.Background(), Clients{EKS: fakeEKS{}, IAM: fakeIAM{}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	n := snap.Inventory.Profile.Network
	// checking if the VPC, its ranges or the service range are wrong
	if n.VpcId != "vpc-0abc" || strings.Join(n.VpcCidrs, ",") != "10.0.0.0/16,100.64.0.0/16" || strings.Join(n.ServiceCidrs, ",") != "172.20.0.0/16" {
		t.Errorf("vpc %q %v service %v", n.VpcId, n.VpcCidrs, n.ServiceCidrs)
	}
	// indexing the subnets by id
	byID := map[string]*snapshotv1alpha1.ProfileSubnet{}
	for _, sn := range n.Subnets {
		byID[sn.Id] = sn
	}
	// checking if subnet-0a lacks its details from EC2, or the unknown subnet was lost or given details
	if a, gone := byID["subnet-0a"], byID["subnet-0gone"]; len(n.Subnets) != 2 || a == nil || a.Cidr != "10.0.0.0/19" || a.Zone != "us-east-2a" || a.AvailableIps != 8000 || gone == nil || gone.Cidr != "" {
		t.Errorf("subnets %v", n.Subnets)
	}
	// checking if the unknown subnet is missing from the errors
	if !slices.ContainsFunc(snap.Inventory.Aws.Errors, func(e string) bool { return strings.HasPrefix(e, "ec2:DescribeSubnets subnet-0gone") }) {
		t.Errorf("the unknown subnet is not recorded: %v", snap.Inventory.Aws.Errors)
	}
}

// check that Collect reads the cluster, Pod Identity, IRSA and Pod Identity roles, add-ons without their values and volumes, and records the failed calls
func TestCollect(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{
		Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "web",
			ManifestJson: `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/web"}}}`}},
		Inventory: &snapshotv1alpha1.Inventory{Volumes: []*snapshotv1alpha1.Volume{
			{Claim: "a", VolumeHandle: "vol-0123456789abcdef0"}, {Claim: "b", VolumeHandle: "vol-0ffffffffffffffff"}}},
	}
	if err := Collect(context.Background(), Clients{EKS: fakeEKS{}, IAM: fakeIAM{}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	inv := snap.Inventory.Aws
	// checking if the cluster's account, issuer, provider id or platform are missing
	if inv.AccountId != "111122223333" || inv.OidcIssuer == "" || snap.Cluster.ProviderId == "" || snap.Cluster.Platform != "eks" {
		t.Errorf("cluster %v %v", inv, snap.Cluster)
	}
	// checking if the association or its role is wrong
	if len(inv.PodIdentityAssociations) != 1 || inv.PodIdentityAssociations[0].RoleArn != "arn:aws:iam::111122223333:role/eso" {
		t.Errorf("pod identity %v", inv.PodIdentityAssociations)
	}
	// checking if the roles, in ARN order eso then web, lack their trust
	if len(inv.IamRoles) != 2 || !inv.IamRoles[0].TrustsPodIdentity || inv.IamRoles[1].OidcProviders[0] != "oidc.eks.us-east-2.amazonaws.com/id/OLD" {
		t.Errorf("roles %v", inv.IamRoles)
	}
	// checking if the add-on is wrong, its configuration holds an API key so only that it has configuration is kept
	if len(inv.Addons) != 1 || inv.Addons[0].Version != "v0.9.0-eksbuild.14" || !inv.Addons[0].HasConfiguration {
		t.Errorf("addons %v", inv.Addons)
	}
	// checking if any of the configuration values reached the snapshot
	if b, _ := protojson.Marshal(snap); strings.Contains(string(b), "0123456789abcdef0123456789abcdef") || strings.Contains(string(b), "replicas") {
		t.Errorf("the add-on's configuration values reached the snapshot: %s", b)
	}
	// checking if the known volume lacks its EBS details
	if a := snap.Inventory.Volumes[0].Aws; a == nil || a.VolumeType != "gp3" || a.Iops != 3000 || !a.Encrypted {
		t.Errorf("volume %v", a)
	}
	// checking if there are other than three errors, the access entries, the missing volume and the missing subnet
	if len(inv.Errors) != 3 {
		t.Errorf("errors %v", inv.Errors)
	}
}

// check that every page of a principal's access policies is read
func TestAccessPoliciesPaged(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{}
	if err := Collect(context.Background(), Clients{EKS: entriesEKS{}, IAM: fakeIAM{}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	e := snap.Inventory.Aws.AccessEntries
	// checking if the entry lacks the policy from the second page
	if len(e) != 1 || len(e[0].Policies) != 2 || e[0].Policies[1].PolicyArn != "edit" {
		t.Errorf("access entries %v", e)
	}
}

// deniedEC2 refuses every call, counting the DescribeVolumes and DescribeSubnets calls apart
// calls counts DescribeVolumes calls and subnetCalls DescribeSubnets calls, each only when set
type deniedEC2 struct{ calls, subnetCalls *int }

// DescribeVolumes counts the call and fails with UnauthorizedOperation
func (d deniedEC2) DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	// checking if the test counts volume calls, if so this one is counted
	if d.calls != nil {
		*d.calls++
	}
	return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "denied"}
}

// DescribeSubnets counts the call and fails with UnauthorizedOperation
func (d deniedEC2) DescribeSubnets(context.Context, *ec2.DescribeSubnetsInput, ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	// checking if the test counts subnet calls, if so this one is counted
	if d.subnetCalls != nil {
		*d.subnetCalls++
	}
	return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "denied"}
}

// DescribeVpcs fails with UnauthorizedOperation
func (d deniedEC2) DescribeVpcs(context.Context, *ec2.DescribeVpcsInput, ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "UnauthorizedOperation", Message: "denied"}
}

// check that without the permission to describe subnets theres one call and one error, not one per subnet
func TestSubnetsDeniedOnce(t *testing.T) {
	calls := 0
	snap := &snapshotv1alpha1.Snapshot{}
	if err := Collect(context.Background(), Clients{EKS: fakeEKS{}, IAM: fakeIAM{}, EC2: deniedEC2{subnetCalls: &calls}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	// collecting the subnet errors
	var subnetErrors []string
	for _, e := range snap.Inventory.Aws.Errors {
		if strings.HasPrefix(e, "ec2:DescribeSubnets") {
			subnetErrors = append(subnetErrors, e)
		}
	}
	// checking if there was other than one call and one error
	if calls != 1 || len(subnetErrors) != 1 {
		t.Errorf("%d calls, errors %v; want one of each", calls, subnetErrors)
	}
}

// check that without the permission to describe volumes theres one call and one error, not one per volume
func TestVolumesDeniedOnce(t *testing.T) {
	calls := 0
	snap := &snapshotv1alpha1.Snapshot{Inventory: &snapshotv1alpha1.Inventory{Volumes: []*snapshotv1alpha1.Volume{
		{VolumeHandle: "vol-1"}, {VolumeHandle: "vol-2"}, {VolumeHandle: "vol-3"}}}}
	if err := Collect(context.Background(), Clients{EKS: fakeEKS{}, IAM: fakeIAM{}, EC2: deniedEC2{calls: &calls}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	// collecting the volume errors
	var volumeErrors []string
	for _, e := range snap.Inventory.Aws.Errors {
		if strings.HasPrefix(e, "EBS") {
			volumeErrors = append(volumeErrors, e)
		}
	}
	// checking if there was other than one call and one error naming all three volumes
	if calls != 1 || len(volumeErrors) != 1 || volumeErrors[0] != "EBS volumes (3): AWS returned UnauthorizedOperation" {
		t.Errorf("%d calls, errors %v", calls, volumeErrors)
	}
}

// check that a ctrl-c during the AWS read stops the export
func TestCollectCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	// canceling before Collect runs, like a ctrl-c
	cancel()
	err := Collect(ctx, Clients{EKS: fakeEKS{}, IAM: fakeIAM{}, EC2: fakeEC2{}}, "prod", "us-east-2", &snapshotv1alpha1.Snapshot{})
	// checking if Collect gave back other than the cancellation
	if !errors.Is(err, context.Canceled) {
		t.Errorf("got %v, want context.Canceled", err)
	}
}

// recordingIAM records the roles GetRole was asked for
type recordingIAM struct {
	// answers every call but GetRole
	fakeIAM
	// the role names GetRole was asked for, in order
	asked *[]string
}

// GetRole records the role name and answers like fakeIAM
func (r recordingIAM) GetRole(ctx context.Context, in *iam.GetRoleInput, opts ...func(*iam.Options)) (*iam.GetRoleOutput, error) {
	*r.asked = append(*r.asked, aws.ToString(in.RoleName))
	return fakeIAM{}.GetRole(ctx, in, opts...)
}

// check that a ServiceAccount annotation naming a role in another account doesnt make the export read that role, and the skipped role is recorded
func TestRolesOfOtherAccountsNotRead(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "web",
				ManifestJson: `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/web"}}}`},
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "spy",
				ManifestJson: `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::999988887777:role/admin"}}}`},
		}}
	var asked []string
	if err := Collect(context.Background(), Clients{EKS: fakeEKS{}, IAM: recordingIAM{asked: &asked}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	// checking if the other account's role was read
	if slices.Contains(asked, "admin") {
		t.Errorf("read a role of another account: asked for %v", asked)
	}
	// checking if the errors dont name the other account
	if errs := strings.Join(snap.GetInventory().GetAws().GetErrors(), "\n"); !strings.Contains(errs, "999988887777") {
		t.Errorf("the skipped role is not recorded: %s", errs)
	}
}

// noArnEKS is fakeEKS for a cluster whose ARN is missing, so its AWS account is unknown
type noArnEKS struct{ fakeEKS }

// DescribeCluster gives back the prod cluster without its ARN
func (noArnEKS) DescribeCluster(context.Context, *eks.DescribeClusterInput, ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	return &eks.DescribeClusterOutput{Cluster: &ekstypes.Cluster{Version: aws.String("1.37")}}, nil
}

// check that no IAM role is read when the cluster's account is unknown, since then no role can be checked as the cluster's own
func TestRolesNotReadWhenAccountUnknown(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{
			{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "spy",
				ManifestJson: `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::999988887777:role/admin"}}}`},
		}}
	var asked []string
	if err := Collect(context.Background(), Clients{EKS: noArnEKS{}, IAM: recordingIAM{asked: &asked}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	// checking if any role was read
	if len(asked) > 0 {
		t.Errorf("read roles %v with the cluster's account unknown", asked)
	}
	// checking if the errors dont say why the roles werent read
	if errs := strings.Join(snap.GetInventory().GetAws().GetErrors(), "\n"); !strings.Contains(errs, "account is unknown") {
		t.Errorf("the unread roles are not recorded: %s", errs)
	}
}

// check that each role's attached and inline policies are read into its statements, with an inline policy's condition kept
func TestRolePolicies(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ServiceAccount", Namespace: "shop", Name: "web",
			ManifestJson: `{"metadata":{"annotations":{"eks.amazonaws.com/role-arn":"arn:aws:iam::111122223333:role/web"}}}`}}}
	if err := Collect(context.Background(), Clients{EKS: fakeEKS{}, IAM: fakeIAM{}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	inv := snap.GetInventory().GetAws()
	// checking if any policy read failed
	if errs := strings.Join(inv.Errors, "\n"); strings.Contains(errs, "polic") {
		t.Fatalf("errors: %v", errs)
	}
	// indexing the statements by role name
	byRole := map[string][]*snapshotv1alpha1.PolicyStatement{}
	for _, r := range inv.IamRoles {
		byRole[r.Arn[strings.LastIndex(r.Arn, "/")+1:]] = r.Statements
	}
	web := byRole["web"]
	// checking if web lacks s3-read's one statement with its actions sorted and both resources
	if len(web) != 1 || web[0].Policy != "s3-read" || !slices.Equal(web[0].Actions, []string{"s3:GetObject", "s3:ListBucket"}) || len(web[0].Resources) != 2 {
		t.Errorf("web's statements: %v", web)
	}
	eso := byRole["eso"]
	// checking if eso lacks the inline statement with its condition, after s3-read's
	if len(eso) != 2 || eso[1].Policy != "secrets" || eso[1].Condition != `{"StringEquals":{"aws:ResourceTag/team":"shop"}}` {
		t.Errorf("eso's statements: %v", eso)
	}
}

// undescribedEKS lists the association but is denied describing it
type undescribedEKS struct{ fakeEKS }

// DescribePodIdentityAssociation is denied
func (undescribedEKS) DescribePodIdentityAssociation(context.Context, *eks.DescribePodIdentityAssociationInput, ...func(*eks.Options)) (*eks.DescribePodIdentityAssociationOutput, error) {
	return nil, &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "not allowed"}
}

// check that an association whose describe is denied is still recorded, with no role, so its ServiceAccount isn't taken to have no association
// https://docs.aws.amazon.com/eks/latest/APIReference/API_ListPodIdentityAssociations.html read 2026-12-29: the list's summaries name the namespace and ServiceAccount, only describe names the role
func TestAssociationUndescribed(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{Name: "prod"}}
	if err := Collect(context.Background(), Clients{EKS: undescribedEKS{}, IAM: fakeIAM{}, EC2: fakeEC2{}}, "prod", "us-east-2", snap); err != nil {
		t.Fatal(err)
	}
	inv := snap.GetInventory().GetAws()
	if a := inv.GetPodIdentityAssociations(); len(a) != 1 || a[0].GetServiceAccount() != "external-secrets" || a[0].GetRoleArn() != "" {
		t.Errorf("associations: %v", a)
	}
	if !slices.ContainsFunc(inv.Errors, func(e string) bool { return strings.Contains(e, "Pod Identity association a-1") }) {
		t.Errorf("the failed describe isn't recorded: %v", inv.Errors)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
