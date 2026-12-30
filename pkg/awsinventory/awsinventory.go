// Package awsinventory reads, read-only, the EKS configuration that lives in AWS rather than in the cluster, for the restore playbook, IRSA roles, Pod Identity, access entries, add-ons and EBS volumes
// a failed call is recorded in the inventory's errors and the other calls still run
package awsinventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/smithy-go"

	"setdrift.io/setdrift-engine/internal/kube"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/profile"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// EKS is the part of the EKS client Collect uses
// the cli passes the AWS SDK's clients and tests pass fakes, so they run without AWS
type EKS interface {
	// reads the cluster's version, OIDC issuer, ARN and network settings
	DescribeCluster(context.Context, *eks.DescribeClusterInput, ...func(*eks.Options)) (*eks.DescribeClusterOutput, error)
	// lists the Pod Identity associations, a page at a time
	ListPodIdentityAssociations(context.Context, *eks.ListPodIdentityAssociationsInput, ...func(*eks.Options)) (*eks.ListPodIdentityAssociationsOutput, error)
	// reads one association for its role
	DescribePodIdentityAssociation(context.Context, *eks.DescribePodIdentityAssociationInput, ...func(*eks.Options)) (*eks.DescribePodIdentityAssociationOutput, error)
	// lists the access entries' principals, a page at a time
	ListAccessEntries(context.Context, *eks.ListAccessEntriesInput, ...func(*eks.Options)) (*eks.ListAccessEntriesOutput, error)
	// reads one access entry's type and Kubernetes groups
	DescribeAccessEntry(context.Context, *eks.DescribeAccessEntryInput, ...func(*eks.Options)) (*eks.DescribeAccessEntryOutput, error)
	// lists one access entry's access policies and their scopes
	ListAssociatedAccessPolicies(context.Context, *eks.ListAssociatedAccessPoliciesInput, ...func(*eks.Options)) (*eks.ListAssociatedAccessPoliciesOutput, error)
	// lists the add-ons' names, a page at a time
	ListAddons(context.Context, *eks.ListAddonsInput, ...func(*eks.Options)) (*eks.ListAddonsOutput, error)
	// reads one add-on's version, role and whether it has configuration values
	DescribeAddon(context.Context, *eks.DescribeAddonInput, ...func(*eks.Options)) (*eks.DescribeAddonOutput, error)
}

// IAM is the part of the IAM client Collect uses, GetRole for the trust policies and the policy reads for what each role may do
type IAM interface {
	// reads a role's trust policy
	GetRole(context.Context, *iam.GetRoleInput, ...func(*iam.Options)) (*iam.GetRoleOutput, error)
	// lists the managed policies attached to a role
	ListAttachedRolePolicies(context.Context, *iam.ListAttachedRolePoliciesInput, ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error)
	// reads a managed policy's default version
	GetPolicy(context.Context, *iam.GetPolicyInput, ...func(*iam.Options)) (*iam.GetPolicyOutput, error)
	// reads the document of one managed policy version
	GetPolicyVersion(context.Context, *iam.GetPolicyVersionInput, ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error)
	// lists the names of a role's inline policies
	ListRolePolicies(context.Context, *iam.ListRolePoliciesInput, ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error)
	// reads one inline policy's document
	GetRolePolicy(context.Context, *iam.GetRolePolicyInput, ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error)
}

// EC2 is the part of the EC2 client Collect uses, DescribeVolumes for the EBS details and DescribeSubnets and DescribeVpcs for the profile's network ranges
type EC2 interface {
	// reads the EBS volumes' type, size, performance, encryption, zone and state
	DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error)
	// reads the subnets' ranges, zones and free addresses
	DescribeSubnets(context.Context, *ec2.DescribeSubnetsInput, ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error)
	// reads the VPC's IPv4 and IPv6 ranges
	DescribeVpcs(context.Context, *ec2.DescribeVpcsInput, ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error)
}

// Clients are the AWS clients Collect calls, bundled so the cli can build them once and pass them in
type Clients struct {
	// reads the cluster, its Pod Identity associations, access entries and add-ons
	EKS EKS
	// reads the roles and their policies
	IAM IAM
	// reads the EBS volumes, subnets and VPC
	EC2 EC2
}

// reads are the IAM actions of every call Collect can make, one per method of the EKS, IAM and EC2 interfaces, docs/cli/permissions/aws.md documents exactly these
var reads = []string{
	"ec2:DescribeSubnets", "ec2:DescribeVolumes", "ec2:DescribeVpcs",
	"eks:DescribeAccessEntry", "eks:DescribeAddon", "eks:DescribeCluster", "eks:DescribePodIdentityAssociation",
	"eks:ListAccessEntries", "eks:ListAddons", "eks:ListAssociatedAccessPolicies", "eks:ListPodIdentityAssociations",
	"iam:GetPolicy", "iam:GetPolicyVersion", "iam:GetRole", "iam:GetRolePolicy", "iam:ListAttachedRolePolicies", "iam:ListRolePolicies",
}

// Reads gives back the IAM action of every call Collect can make, sorted, for the permissions docs, the cloud read's call record and their tests
func Reads() []string { return slices.Clone(reads) }

// Collect takes the AWS clients, the EKS cluster's name and region and the snapshot, reads the AWS side of the cluster into snap.Inventory.Aws, and fills in the EBS details of snap's volumes
// it gives back an error only when the cluster cant be described or ctx is done, every other failure is recorded in the inventory's errors
func Collect(ctx context.Context, c Clients, cluster, region string, snap *snapshotv1alpha1.Snapshot) error {
	// checking if the snapshot has no inventory yet, if so one is started for the AWS part to go in
	if snap.Inventory == nil {
		snap.Inventory = &snapshotv1alpha1.Inventory{}
	}
	inv := &snapshotv1alpha1.AwsInventory{ClusterName: cluster, Region: region}
	snap.Inventory.Aws = inv
	// fail records a failed call in the inventory's errors, so the other calls still run, invoking short to keep the error brief, its defined below
	fail := func(what string, err error) {
		inv.Errors = append(inv.Errors, fmt.Sprintf("%s: %s", what, short(err)))
	}
	// invoking DescribeCluster, the only call whose failure is a terminal error, since every other read needs the cluster
	dc, err := c.EKS.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(cluster)})
	if err != nil {
		return fmt.Errorf("reading EKS cluster %s in %s: %w", cluster, region, err)
	}
	// taking the Kubernetes version, the OIDC issuer, the account id from the cluster ARN, and the ARN as the provider id when the snapshot has none
	ec := dc.Cluster
	inv.KubernetesVersion = aws.ToString(ec.Version)
	// checking if the cluster has an OIDC identity, if so its issuer is kept, IRSA roles trust it
	if ec.Identity != nil && ec.Identity.Oidc != nil {
		inv.OidcIssuer = aws.ToString(ec.Identity.Oidc.Issuer)
	}
	// checking if the cluster has an ARN, if so the account and provider id come from it
	if arn := aws.ToString(ec.Arn); arn != "" {
		// checking if the ARN has an account part, the fifth one, if so thats the cluster's account
		if parts := strings.Split(arn, ":"); len(parts) > 4 {
			inv.AccountId = parts[4]
		}
		// checking if the snapshot's cluster has no provider id yet, if so the ARN becomes it
		if snap.Cluster != nil && snap.Cluster.ProviderId == "" {
			snap.Cluster.ProviderId = arn
		}
	}
	// invoking eksNetwork to read the VPC, subnets, security groups, service network and API endpoint from the cluster, its defined below
	// then invoking profile.AddEKS to add them to the profile, its defined in pkg/profile/nodes.go
	snap.Inventory.Profile = profile.AddEKS(snap.Inventory.Profile, eksNetwork(ec, inv.AccountId, region))
	// checking if the snapshot has a cluster, if so its marked as EKS
	if snap.Cluster != nil {
		snap.Cluster.Platform = "eks"
	}

	// gathering every role before iamRoles reads them, those Pod Identity associations use and those ServiceAccounts name for IRSA
	roles := map[string]bool{}
	// invoking podIdentity to read the associations and add their roles, its defined below
	podIdentity(ctx, c.EKS, cluster, inv, roles, fail)
	// going over the snapshot's resources looking for ServiceAccounts
	for _, r := range snap.Resources {
		// checking if its a core ServiceAccount
		if r.Kind == "ServiceAccount" && r.ApiVersion == "v1" {
			// invoking kube.ManifestAnnotation and checking if it names an IRSA role, its defined in internal/kube/kube.go
			if arn := kube.ManifestAnnotation(r.ManifestJson, capability.IdentityAnnotation(capability.AWS)); arn != "" {
				roles[arn] = true
			}
		}
	}
	// invoking iamRoles, accessEntries, addons and volumes to read the rest, theyre defined below
	iamRoles(ctx, c.IAM, roles, inv, fail)
	accessEntries(ctx, c.EKS, cluster, inv, fail)
	addons(ctx, c.EKS, cluster, inv, fail)
	volumes(ctx, c.EC2, snap.Inventory.Volumes, fail)
	// invoking network to read the ranges of the subnets and the VPC the profile names, its defined below
	network(ctx, c.EC2, snap.Inventory, fail)
	// after a ctrl-c every call fails at once, so the export stops rather than write an inventory of "context canceled"
	return ctx.Err()
}

// podIdentity lists and describes every Pod Identity association into the inventory, sorted by namespace and ServiceAccount, and adds their roles to roles
// a failed call goes to fail, a failed list stops it, a failed describe keeps that association with no role
func podIdentity(ctx context.Context, c EKS, cluster string, inv *snapshotv1alpha1.AwsInventory, roles map[string]bool, fail func(string, error)) {
	var token *string
	// going over each page of associations
	for {
		out, err := c.ListPodIdentityAssociations(ctx, &eks.ListPodIdentityAssociationsInput{ClusterName: aws.String(cluster), NextToken: token})
		// checking if the list failed, if so its recorded and podIdentity stops
		if err != nil {
			fail("Pod Identity associations", err)
			return
		}
		// going over each association on the page, describing it for its role
		for _, a := range out.Associations {
			d, err := c.DescribePodIdentityAssociation(ctx, &eks.DescribePodIdentityAssociationInput{
				ClusterName: aws.String(cluster), AssociationId: a.AssociationId,
			})
			// checking if the describe failed, if so its recorded, and the association kept with no role, so its ServiceAccount isn't taken to have none
			if err != nil {
				fail("Pod Identity association "+aws.ToString(a.AssociationId), err)
				inv.PodIdentityAssociations = append(inv.PodIdentityAssociations, &snapshotv1alpha1.PodIdentityAssociation{
					Namespace: aws.ToString(a.Namespace), ServiceAccount: aws.ToString(a.ServiceAccount),
				})
				continue
			}
			role := aws.ToString(d.Association.RoleArn)
			inv.PodIdentityAssociations = append(inv.PodIdentityAssociations, &snapshotv1alpha1.PodIdentityAssociation{
				Namespace: aws.ToString(a.Namespace), ServiceAccount: aws.ToString(a.ServiceAccount), RoleArn: role,
			})
			roles[role] = true
		}
		// checking if theres no next page, if so the loop ends
		if token = out.NextToken; token == nil {
			break
		}
	}
	// sorting by namespace and ServiceAccount so the inventory comes out the same every run
	sort.Slice(inv.PodIdentityAssociations, func(i, j int) bool {
		a, b := inv.PodIdentityAssociations[i], inv.PodIdentityAssociations[j]
		return a.Namespace+"/"+a.ServiceAccount < b.Namespace+"/"+b.ServiceAccount
	})
}

// arnAccount gives back the account of an ARN, arn:<partition>:<service>:<region>:<account>:..., or empty when it isnt one
func arnAccount(arn string) string {
	// checking if it has all six parts and starts with arn, if so the fifth part is the account
	if parts := strings.SplitN(arn, ":", 6); len(parts) == 6 && parts[0] == "arn" {
		return parts[4]
	}
	return ""
}

// trustPolicy is the part of an IAM trust policy iamRoles reads, each statement's federated and service principals, which can be a string or a list
type trustPolicy struct {
	// the policy's statements
	Statement []struct {
		// who the statement lets assume the role
		Principal struct {
			// the OIDC providers trusted, for IRSA
			Federated any `json:"Federated"`
			// the AWS services trusted, like pods.eks.amazonaws.com for Pod Identity
			Service any `json:"Service"`
		} `json:"Principal"`
	} `json:"Statement"`
}

// iamRoles takes the role ARNs and reads each role's trust policy into the inventory in ARN order, which OIDC providers it trusts for IRSA and whether it trusts Pod Identity
// it also reads the statements of each role's policies, what the role may do, for the identity report
func iamRoles(ctx context.Context, c IAM, roles map[string]bool, inv *snapshotv1alpha1.AwsInventory, fail func(string, error)) {
	arns := make([]string, 0, len(roles))
	// collecting the ARNs so theyre read in a stable order
	for arn := range roles {
		// checking if the ARN is empty, like a Pod Identity association without a role, those are left out
		if arn != "" {
			arns = append(arns, arn)
		}
	}
	sort.Strings(arns)
	// checking if the cluster's account is unknown, if so no role is read, since theres no way to tell which roles are the cluster's own
	if inv.AccountId == "" && len(arns) > 0 {
		fail("IAM roles", fmt.Errorf("not read: the cluster's AWS account is unknown, so %d role(s) named by its ServiceAccounts and Pod Identity associations cant be checked as its own", len(arns)))
		return
	}
	// docs maps a managed policy ARN to its statements, so each policy is read once
	docs := map[string][]*snapshotv1alpha1.PolicyStatement{}
	// going over each role
	for _, arn := range arns {
		// checking if the role is outside the cluster's own account, if so its recorded and skipped, invoking arnAccount for the account, its defined above
		// a ServiceAccount annotation can name any role ARN, and anyone who can write one in a namespace could otherwise have the export read and record the trust policy of a role they choose
		if account := arnAccount(arn); account != inv.AccountId {
			fail("IAM role "+arn, fmt.Errorf("not read: account %s is not the cluster's (%s)", account, inv.AccountId))
			continue
		}
		// the role's name is the last part of the ARN, after any path
		name := arn[strings.LastIndex(arn, "/")+1:]
		// invoking GetRole for the role's trust policy
		out, err := c.GetRole(ctx, &iam.GetRoleInput{RoleName: aws.String(name)})
		// checking if the role couldnt be read, if so its recorded and skipped
		if err != nil {
			fail("IAM role "+name, err)
			continue
		}
		role := &snapshotv1alpha1.IamRole{Arn: arn}
		// invoking parseTrust to read the trust policy, its defined below, a policy that doesnt parse is recorded but the role is still listed
		if role.OidcProviders, role.TrustsPodIdentity, err = parseTrust(aws.ToString(out.Role.AssumeRolePolicyDocument)); err != nil {
			fail("trust policy of IAM role "+name, err)
		}
		// invoking rolePolicies for what the role may do, its defined in policies.go
		rolePolicies(ctx, c, name, role, docs, fail)
		inv.IamRoles = append(inv.IamRoles, role)
	}
}

// ReadRoles takes the IAM client, the account and role ARNs, and reads each role in that account, its trust and every statement of its policies
// the agent's cloud read reads its own role this way before anything else, to check it holds no more than it should
// it gives back the roles read and each failure as one line, a role outside the account is never read
func ReadRoles(ctx context.Context, c IAM, account string, arns []string) ([]*snapshotv1alpha1.IamRole, []string) {
	inv := &snapshotv1alpha1.AwsInventory{AccountId: account}
	roles := map[string]bool{}
	// going through the ARNs into the set iamRoles reads
	for _, a := range arns {
		roles[a] = true
	}
	// invoking iamRoles, its defined above
	iamRoles(ctx, c, roles, inv, func(what string, err error) { inv.Errors = append(inv.Errors, fmt.Sprintf("%s: %s", what, short(err))) })
	return inv.IamRoles, inv.Errors
}

// parseTrust takes a role's trust policy, URL-encoded JSON as IAM gives it back, and reads the OIDC providers it trusts, and whether it trusts Pod Identity
func parseTrust(doc string) (oidcProviders []string, podIdentity bool, err error) {
	// decoding the URL-encoding IAM wraps the JSON in
	raw, err := url.QueryUnescape(doc)
	if err != nil {
		return nil, false, err
	}
	var tp trustPolicy
	if err := json.Unmarshal([]byte(raw), &tp); err != nil {
		return nil, false, err
	}
	// going over each statement
	for _, st := range tp.Statement {
		// going over each federated principal, invoking strs since it can be a string or a list, its defined below
		for _, f := range strs(st.Principal.Federated) {
			// checking if its an OIDC provider ARN, if so the provider after oidc-provider/ is kept
			if _, provider, ok := strings.Cut(f, ":oidc-provider/"); ok {
				oidcProviders = append(oidcProviders, provider)
			}
		}
		// checking if the EKS Pod Identity service is a trusted principal, if so the role trusts Pod Identity, invoking strs, its defined below
		if slices.Contains(strs(st.Principal.Service), "pods.eks.amazonaws.com") {
			podIdentity = true
		}
	}
	return oidcProviders, podIdentity, nil
}

// accessEntries lists and describes the access entries into the inventory, sorted by principal, with their type, Kubernetes groups and access policies
// each policy keeps its scope, the cluster or namespaces
func accessEntries(ctx context.Context, c EKS, cluster string, inv *snapshotv1alpha1.AwsInventory, fail func(string, error)) {
	var token *string
	var principals []string
	// going over each page of access entries
	for {
		out, err := c.ListAccessEntries(ctx, &eks.ListAccessEntriesInput{ClusterName: aws.String(cluster), NextToken: token})
		// checking if the list failed, if so its recorded and accessEntries stops
		if err != nil {
			fail("access entries", err)
			return
		}
		principals = append(principals, out.AccessEntries...)
		// checking if theres no next page, if so the loop ends
		if token = out.NextToken; token == nil {
			break
		}
	}
	sort.Strings(principals)
	// going over each principal to describe its entry
	for _, p := range principals {
		d, err := c.DescribeAccessEntry(ctx, &eks.DescribeAccessEntryInput{ClusterName: aws.String(cluster), PrincipalArn: aws.String(p)})
		// checking if the describe failed, if so its recorded and this entry skipped
		if err != nil {
			fail("access entry "+p, err)
			continue
		}
		e := &snapshotv1alpha1.AccessEntry{
			PrincipalArn:     p,
			Type:             aws.ToString(d.AccessEntry.Type),
			KubernetesGroups: d.AccessEntry.KubernetesGroups,
		}
		var polToken *string
		// going over each page of the entry's access policies
		for {
			pols, err := c.ListAssociatedAccessPolicies(ctx, &eks.ListAssociatedAccessPoliciesInput{
				ClusterName: aws.String(cluster), PrincipalArn: aws.String(p), NextToken: polToken,
			})
			// checking if the list failed, if so its recorded and the entry is kept with the policies read so far
			if err != nil {
				fail("access policies of "+p, err)
				break
			}
			// going over each policy on the page
			for _, ap := range pols.AssociatedAccessPolicies {
				pol := &snapshotv1alpha1.AccessPolicy{PolicyArn: aws.ToString(ap.PolicyArn)}
				// checking if the policy has a scope, if so its type and namespaces are kept
				if ap.AccessScope != nil {
					pol.Scope = string(ap.AccessScope.Type)
					pol.Namespaces = ap.AccessScope.Namespaces
				}
				e.Policies = append(e.Policies, pol)
			}
			// checking if theres no next page, if so the loop ends
			if polToken = pols.NextToken; polToken == nil {
				break
			}
		}
		inv.AccessEntries = append(inv.AccessEntries, e)
	}
}

// addons lists and describes the add-ons into the inventory, sorted by name, with their version, ServiceAccount role and whether they have configuration values
func addons(ctx context.Context, c EKS, cluster string, inv *snapshotv1alpha1.AwsInventory, fail func(string, error)) {
	var token *string
	var names []string
	// going over each page of add-ons
	for {
		out, err := c.ListAddons(ctx, &eks.ListAddonsInput{ClusterName: aws.String(cluster), NextToken: token})
		// checking if the list failed, if so its recorded and addons stops
		if err != nil {
			fail("add-ons", err)
			return
		}
		names = append(names, out.Addons...)
		// checking if theres no next page, if so the loop ends
		if token = out.NextToken; token == nil {
			break
		}
	}
	sort.Strings(names)
	// going over each add-on to describe it
	for _, n := range names {
		d, err := c.DescribeAddon(ctx, &eks.DescribeAddonInput{ClusterName: aws.String(cluster), AddonName: aws.String(n)})
		// checking if the describe failed, if so its recorded and this add-on skipped
		if err != nil {
			fail("add-on "+n, err)
			continue
		}
		// only whether it has configuration is kept, the values can hold secrets and are never kept
		inv.Addons = append(inv.Addons, &snapshotv1alpha1.Addon{
			Name:                  n,
			Version:               aws.ToString(d.Addon.AddonVersion),
			ServiceAccountRoleArn: aws.ToString(d.Addon.ServiceAccountRoleArn),
			HasConfiguration:      strings.TrimSpace(aws.ToString(d.Addon.ConfigurationValues)) != "",
		})
	}
}

// describeVolumesBatch is how many volume ids one DescribeVolumes call asks for, under the API's 500, so one call's response stays small
const describeVolumesBatch = 200

// volumes takes the snapshot's volumes and fills in the EBS details of those with an EBS volume id
func volumes(ctx context.Context, c EC2, vols []*snapshotv1alpha1.Volume, fail func(string, error)) {
	byID := map[string][]*snapshotv1alpha1.Volume{}
	var ids []string
	// going over each volume, grouping them by EBS volume id, since several claims can name the same one
	for _, v := range vols {
		// checking if the handle is an EBS volume id
		if strings.HasPrefix(v.VolumeHandle, "vol-") {
			// checking if this id is new, if so its asked for once
			if _, ok := byID[v.VolumeHandle]; !ok {
				ids = append(ids, v.VolumeHandle)
			}
			byID[v.VolumeHandle] = append(byID[v.VolumeHandle], v)
		}
	}
	// DescribeVolumes takes up to 500 ids, but one missing id fails the call for all of them, so then it falls back to one call per id
	// any other failure, like access denied, would fail every id too, so its recorded once for the batch
	// going over the ids in batches
	for start := 0; start < len(ids); start += describeVolumesBatch {
		batch := ids[start:min(start+describeVolumesBatch, len(ids))]
		out, err := c.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: batch})
		// checking if the batch call failed
		if err != nil {
			// invoking notFound and checking if the failure is anything but a missing volume, if so its recorded once for the batch, its defined below
			if !notFound(err) {
				fail(fmt.Sprintf("EBS volumes (%d)", len(batch)), err)
				continue
			}
			// going over each id in the batch, asking for it alone
			for _, id := range batch {
				one, err := c.DescribeVolumes(ctx, &ec2.DescribeVolumesInput{VolumeIds: []string{id}})
				// checking if this one failed, if so its recorded and skipped
				if err != nil {
					fail("EBS volume "+id, err)
					continue
				}
				// invoking record to copy the details onto the snapshot's volumes, its defined below
				record(one, byID)
			}
			continue
		}
		// invoking record to copy the details onto the snapshot's volumes, its defined below
		record(out, byID)
	}
}

// subnetNotFound tells if err is EC2's error for a subnet that doesnt exist
func subnetNotFound(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "InvalidSubnetID.NotFound"
}

// notFound tells if err is EC2's error for a volume that doesnt exist
func notFound(err error) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == "InvalidVolume.NotFound"
}

// record takes a DescribeVolumes answer and the snapshot's volumes by id, and copies each described volume's attributes onto the snapshot volumes with its id
func record(out *ec2.DescribeVolumesOutput, byID map[string][]*snapshotv1alpha1.Volume) {
	// going over each described volume
	for _, ev := range out.Volumes {
		a := &snapshotv1alpha1.AwsVolume{
			VolumeType:       string(ev.VolumeType),
			SizeGib:          aws.ToInt32(ev.Size),
			Iops:             aws.ToInt32(ev.Iops),
			Throughput:       aws.ToInt32(ev.Throughput),
			Encrypted:        aws.ToBool(ev.Encrypted),
			KmsKeyId:         aws.ToString(ev.KmsKeyId),
			AvailabilityZone: aws.ToString(ev.AvailabilityZone),
			State:            string(ev.State),
		}
		// going over each snapshot volume with this id, they all share the same details
		for _, v := range byID[aws.ToString(ev.VolumeId)] {
			v.Aws = a
		}
	}
}

// strs takes a policy principal, a string or a list of them, and gives it back as a list, anything else gives nil
func strs(v any) []string {
	// checking if its a single string or a list
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		// going over the list, keeping only its strings
		for _, s := range t {
			// checking if the item is a string
			if str, ok := s.(string); ok {
				out = append(out, str)
			}
		}
		return out
	}
	return nil
}

// short gives back an AWS error's code and message, without the request ids that make every error look different
func short(err error) string {
	var api smithy.APIError
	// checking if its an AWS API error, if so only its code and message are kept
	if errors.As(err, &api) {
		return api.ErrorCode() + ": " + api.ErrorMessage()
	}
	return err.Error()
}

// eksNetwork takes the cluster as DescribeCluster gave it and gives back what it says about the network, for the profile
// it needs no call beyond the one Collect already makes
func eksNetwork(ec *ekstypes.Cluster, account, region string) profile.EKS {
	e := profile.EKS{Account: account, Region: region}
	// checking if the cluster has its VPC settings, if so they are copied
	if v := ec.ResourcesVpcConfig; v != nil {
		e.VpcID = aws.ToString(v.VpcId)
		e.SubnetIDs = v.SubnetIds
		e.SecurityGroupIDs = v.SecurityGroupIds
		e.ClusterSecurityGroupID = aws.ToString(v.ClusterSecurityGroupId)
		e.EndpointPublicAccess = v.EndpointPublicAccess
		e.EndpointPrivateAccess = v.EndpointPrivateAccess
		e.PublicAccessCIDRs = v.PublicAccessCidrs
	}
	// checking if the cluster has its Kubernetes network settings, if so they are copied
	if k := ec.KubernetesNetworkConfig; k != nil {
		e.ServiceIPv4CIDR = aws.ToString(k.ServiceIpv4Cidr)
		e.ServiceIPv6CIDR = aws.ToString(k.ServiceIpv6Cidr)
		e.IPFamily = string(k.IpFamily)
	}
	return e
}

// network takes the inventory and reads from EC2 the range, zone and free addresses of each subnet the profile names, and the VPC's ranges
// a refused or failed call is recorded and the profile keeps what the cluster said
func network(ctx context.Context, c EC2, inv *snapshotv1alpha1.Inventory, fail func(string, error)) {
	// invoking profile.SubnetIDs for the subnets to read, its defined in pkg/profile/nodes.go
	ids := profile.SubnetIDs(inv.Profile)
	// checking if there are any, if so they are read in one call
	if len(ids) > 0 {
		out, err := c.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: ids})
		// checking if the call failed for anything but an unknown subnet, like access denied, which would fail every id too, so its recorded once
		// invoking subnetNotFound for that, its defined above
		if err != nil && !subnetNotFound(err) {
			fail(fmt.Sprintf("ec2:DescribeSubnets (%d subnets)", len(ids)), err)
			out = &ec2.DescribeSubnetsOutput{}
		} else if err != nil {
			// one unknown id fails the call for all of them, so then each is read on its own
			out = &ec2.DescribeSubnetsOutput{}
			// going through the ids one at a time
			for _, id := range ids {
				one, err := c.DescribeSubnets(ctx, &ec2.DescribeSubnetsInput{SubnetIds: []string{id}})
				// checking if this one failed, if so its recorded and skipped
				if err != nil {
					fail("ec2:DescribeSubnets "+id, err)
					continue
				}
				out.Subnets = append(out.Subnets, one.Subnets...)
			}
		}
		// going through the subnets EC2 described
		for _, sn := range out.Subnets {
			// invoking profile.AddSubnetDetails to fill in the subnet everywhere the profile lists it, its defined in pkg/profile/nodes.go
			inv.Profile = profile.AddSubnetDetails(inv.Profile, aws.ToString(sn.SubnetId), aws.ToString(sn.CidrBlock), aws.ToString(sn.AvailabilityZone), aws.ToInt32(sn.AvailableIpAddressCount))
		}
	}
	vpc := inv.Profile.GetNetwork().GetVpcId()
	// checking if the profile names no VPC, if so network stops here
	if vpc == "" {
		return
	}
	out, err := c.DescribeVpcs(ctx, &ec2.DescribeVpcsInput{VpcIds: []string{vpc}})
	// checking if the call failed, if so its recorded and the profile keeps its ranges as they were
	if err != nil {
		fail("ec2:DescribeVpcs "+vpc, err)
		return
	}
	// going through what EC2 gave back, the VPC asked for
	for _, v := range out.Vpcs {
		var cidrs []string
		// going through its IPv4 ranges, the first one and any added later
		for _, a := range v.CidrBlockAssociationSet {
			cidrs = append(cidrs, aws.ToString(a.CidrBlock))
		}
		// going through its IPv6 ranges
		for _, a := range v.Ipv6CidrBlockAssociationSet {
			cidrs = append(cidrs, aws.ToString(a.Ipv6CidrBlock))
		}
		// invoking profile.AddVpcCidrs to add them, its defined in pkg/profile/nodes.go
		inv.Profile = profile.AddVpcCidrs(inv.Profile, aws.ToString(v.VpcId), cidrs)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
