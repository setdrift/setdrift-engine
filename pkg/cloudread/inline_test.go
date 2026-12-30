// tests the agent's inline cloud read against fake clouds: the identity and cluster checks, the must-not refusal, the deadline and the replay between reads

package cloudread

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	ekstypes "github.com/aws/aws-sdk-go-v2/service/eks/types"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// the fake AWS cluster's values
const (
	account   = "111122223333"
	issuer    = "https://oidc.eks.us-east-2.amazonaws.com/id/EXAMPLE"
	agentRole = "arn:aws:iam::111122223333:role/sd-aws-cloudread-shop-role"
)

// fakeAWS is an EKS cluster with one add-on, the agent's role holding the policy given, and a count of every call
type fakeAWS struct {
	// the inline policy on the agent's role, JSON
	policy string
	// the issuer and account the cluster has
	issuer, account string
	// blocks every add-on call until the context ends, for the deadline test
	hang  bool
	calls *atomic.Int32
}

func (f fakeAWS) n() { f.calls.Add(1) }

func (f fakeAWS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(account), Arn: aws.String("arn:aws:sts::111122223333:assumed-role/sd-aws-cloudread-shop-role/eks-shop-pod")}, nil
}

func (f fakeAWS) DescribeCluster(context.Context, *eks.DescribeClusterInput, ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	f.n()
	return &eks.DescribeClusterOutput{Cluster: &ekstypes.Cluster{Arn: aws.String("arn:aws:eks:us-east-2:" + f.account + ":cluster/shop"), Version: aws.String("1.33"),
		Identity: &ekstypes.Identity{Oidc: &ekstypes.OIDC{Issuer: aws.String(f.issuer)}}}}, nil
}

func (f fakeAWS) ListPodIdentityAssociations(context.Context, *eks.ListPodIdentityAssociationsInput, ...func(*eks.Options)) (*eks.ListPodIdentityAssociationsOutput, error) {
	f.n()
	return &eks.ListPodIdentityAssociationsOutput{}, nil
}

func (f fakeAWS) DescribePodIdentityAssociation(context.Context, *eks.DescribePodIdentityAssociationInput, ...func(*eks.Options)) (*eks.DescribePodIdentityAssociationOutput, error) {
	f.n()
	return nil, nil
}

func (f fakeAWS) ListAccessEntries(context.Context, *eks.ListAccessEntriesInput, ...func(*eks.Options)) (*eks.ListAccessEntriesOutput, error) {
	f.n()
	return &eks.ListAccessEntriesOutput{}, nil
}

func (f fakeAWS) DescribeAccessEntry(context.Context, *eks.DescribeAccessEntryInput, ...func(*eks.Options)) (*eks.DescribeAccessEntryOutput, error) {
	f.n()
	return nil, nil
}

func (f fakeAWS) ListAssociatedAccessPolicies(context.Context, *eks.ListAssociatedAccessPoliciesInput, ...func(*eks.Options)) (*eks.ListAssociatedAccessPoliciesOutput, error) {
	f.n()
	return nil, nil
}

func (f fakeAWS) ListAddons(ctx context.Context, _ *eks.ListAddonsInput, _ ...func(*eks.Options)) (*eks.ListAddonsOutput, error) {
	f.n()
	if f.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &eks.ListAddonsOutput{Addons: []string{"vpc-cni"}}, nil
}

func (f fakeAWS) DescribeAddon(context.Context, *eks.DescribeAddonInput, ...func(*eks.Options)) (*eks.DescribeAddonOutput, error) {
	f.n()
	return &eks.DescribeAddonOutput{Addon: &ekstypes.Addon{AddonVersion: aws.String("v1.19.0"), ConfigurationValues: aws.String("token: abc")}}, nil
}

func (f fakeAWS) GetRole(_ context.Context, in *iam.GetRoleInput, _ ...func(*iam.Options)) (*iam.GetRoleOutput, error) {
	f.n()
	doc := url.QueryEscape(`{"Statement":[{"Principal":{"Service":"pods.eks.amazonaws.com"}}]}`)
	return &iam.GetRoleOutput{Role: &iamtypes.Role{RoleName: in.RoleName, AssumeRolePolicyDocument: aws.String(doc)}}, nil
}

func (f fakeAWS) ListAttachedRolePolicies(context.Context, *iam.ListAttachedRolePoliciesInput, ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	f.n()
	return &iam.ListAttachedRolePoliciesOutput{}, nil
}

func (f fakeAWS) GetPolicy(context.Context, *iam.GetPolicyInput, ...func(*iam.Options)) (*iam.GetPolicyOutput, error) {
	f.n()
	return nil, nil
}

func (f fakeAWS) GetPolicyVersion(context.Context, *iam.GetPolicyVersionInput, ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error) {
	f.n()
	return nil, nil
}

func (f fakeAWS) ListRolePolicies(context.Context, *iam.ListRolePoliciesInput, ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	f.n()
	return &iam.ListRolePoliciesOutput{PolicyNames: []string{"sd-cloudread"}}, nil
}

func (f fakeAWS) GetRolePolicy(context.Context, *iam.GetRolePolicyInput, ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error) {
	f.n()
	return &iam.GetRolePolicyOutput{PolicyDocument: aws.String(url.QueryEscape(f.policy))}, nil
}

func (f fakeAWS) DescribeVolumes(context.Context, *ec2.DescribeVolumesInput, ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	f.n()
	return &ec2.DescribeVolumesOutput{}, nil
}

func (f fakeAWS) DescribeSubnets(context.Context, *ec2.DescribeSubnetsInput, ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	f.n()
	return &ec2.DescribeSubnetsOutput{}, nil
}

func (f fakeAWS) DescribeVpcs(context.Context, *ec2.DescribeVpcsInput, ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	f.n()
	return &ec2.DescribeVpcsOutput{}, nil
}

// policyJSON gives back a policy allowing the actions given
func policyJSON(actions ...string) string {
	b, _ := json.Marshal(map[string]any{"Statement": []map[string]any{{"Effect": "Allow", "Action": actions, "Resource": "*"}}})
	return string(b)
}

// token writes a ServiceAccount token issued by iss into a temporary file and gives back its path, the signature is fake since only iss is read
func token(t *testing.T, iss string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"` + iss + `","sub":"system:serviceaccount:setdrift:setdrift-agent"}`))
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte("eyJhbGciOiJSUzI1NiJ9."+payload+".c2ln"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// awsReader gives back an Inline reading fake, with the token issued by iss
func awsReader(t *testing.T, f fakeAWS, iss string) *Inline {
	tok := token(t, iss)
	return &Inline{Provider: AWS, Cluster: Cluster{Name: "shop"}, Namespace: "setdrift", ServiceAccount: "setdrift-agent",
		Env: func(k string) string {
			if k == "AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE" {
				return tok
			}
			return ""
		},
		ConnectAWS: func(context.Context, string) (awsinventory.Clients, STS, error) {
			return awsinventory.Clients{EKS: f, IAM: f, EC2: f}, f, nil
		}}
}

// newFake gives back the fake cluster with the agent's role holding the read set
func newFake() fakeAWS {
	return fakeAWS{policy: policyJSON(awsinventory.Reads()...), issuer: issuer, account: account, calls: &atomic.Int32{}}
}

// findings gives back the codes of the snapshot's findings
func codes(s *snapshotv1alpha1.Snapshot) string {
	var out []string
	for _, f := range s.Findings {
		out = append(out, f.Code+"/"+strings.TrimPrefix(f.Severity.String(), "SEVERITY_"))
	}
	return strings.Join(out, ",")
}

// check a clean EKS read: the region from the token, everything read, the role and issuer recorded, and the add-on's values never kept
func TestInlineAWS(t *testing.T) {
	f := newFake()
	r := awsReader(t, f, issuer)
	snap := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{}}
	r.Apply(context.Background(), snap, nil, Now)
	cr := snap.Inventory.CloudRead
	if cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK || cr.Identity != agentRole || cr.Cluster.Location != "us-east-2" || cr.Cluster.Account != account {
		t.Fatalf("cloud_read %v", cr)
	}
	if snap.Inventory.Aws == nil || len(snap.Inventory.Aws.Addons) != 1 || !snap.Inventory.Aws.Addons[0].HasConfiguration {
		t.Errorf("inventory %v", snap.Inventory.Aws)
	}
	if c := codes(snap); c != "CLOUD_EXTRA_ACCESS/INFO" {
		t.Errorf("findings %s, want only the not-checked note", c)
	}
	onceEach(t, cr, "eks:DescribeCluster", "iam:GetRole")
}

// onceEach fails the test when a permission was called more than once in a read, as when the identity check and the inventory read each made the same call
func onceEach(t *testing.T, cr *snapshotv1alpha1.CloudRead, perms ...string) {
	t.Helper()
	for _, c := range cr.Calls {
		if slices.Contains(perms, c.Permission) && c.Count != 1 {
			t.Errorf("%s was called %d times in one read, want once", c.Permission, c.Count)
		}
	}
}

// check that holding a broad or secret-reading grant stops the read before the inventory read, with the grant named
func TestInlineAWSRefused(t *testing.T) {
	for name, policy := range map[string]string{
		"ReadOnlyAccess-like wildcard": policyJSON(append(awsinventory.Reads(), "s3:Get*")...),
		"secret value":                 policyJSON(append(awsinventory.Reads(), "secretsmanager:GetSecretValue")...),
		"pass role":                    policyJSON(append(awsinventory.Reads(), "iam:PassRole")...),
	} {
		f := newFake()
		f.policy = policy
		snap := &snapshotv1alpha1.Snapshot{}
		awsReader(t, f, issuer).Apply(context.Background(), snap, nil, Now)
		cr := snap.Inventory.CloudRead
		if cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS || snap.Inventory.Aws != nil {
			t.Errorf("%s: state %v, inventory %v", name, cr.State, snap.Inventory.Aws)
		}
		if c := codes(snap); c != "UNREAD_CLOUD/ERROR" || !strings.Contains(snap.Findings[0].Message, "no setting to turn this off") {
			t.Errorf("%s: findings %s %v", name, c, snap.Findings)
		}
	}
}

// check that an extra harmless read only warns and the read goes on
func TestInlineAWSExtra(t *testing.T) {
	f := newFake()
	f.policy = policyJSON(append(awsinventory.Reads(), "ec2:DescribeInstances")...)
	snap := &snapshotv1alpha1.Snapshot{}
	awsReader(t, f, issuer).Apply(context.Background(), snap, nil, Now)
	cr := snap.Inventory.CloudRead
	if cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK || strings.Join(cr.ExtraAccess, ",") != "ec2:DescribeInstances" || codes(snap) != "CLOUD_EXTRA_ACCESS/WARNING" {
		t.Errorf("cloud_read %v, findings %s", cr, codes(snap))
	}
}

// check that another cluster's issuer or account stops the read after the cluster call
func TestInlineAWSWrongCluster(t *testing.T) {
	f := newFake()
	f.issuer = "https://oidc.eks.us-east-2.amazonaws.com/id/OTHER"
	snap := &snapshotv1alpha1.Snapshot{}
	awsReader(t, f, issuer).Apply(context.Background(), snap, nil, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER || f.calls.Load() != 1 {
		t.Errorf("issuer: state %v after %d calls", cr.State, f.calls.Load())
	}
	f = newFake()
	f.account = "210987654321"
	snap = &snapshotv1alpha1.Snapshot{}
	awsReader(t, f, issuer).Apply(context.Background(), snap, nil, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER || !strings.Contains(snap.Findings[0].Message, "account 210987654321") {
		t.Errorf("account: %v %v", cr.State, snap.Findings)
	}
	// a token whose issuer isnt in EKS's form, like a kind cluster's, cant be compared, so the account decides and the read goes on
	f = newFake()
	snap = &snapshotv1alpha1.Snapshot{}
	r := awsReader(t, f, "https://kubernetes.default.svc.cluster.local")
	r.Cluster.Location = "us-east-2"
	r.Apply(context.Background(), snap, nil, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK {
		t.Errorf("uncomparable issuer: %v", cr.State)
	}
}

// check that no workload identity is NO_IDENTITY, with the reason
func TestInlineNoIdentity(t *testing.T) {
	r := &Inline{Provider: AWS, Cluster: Cluster{Name: "shop", Location: "us-east-2"}, Env: func(string) string { return "" }}
	snap := &snapshotv1alpha1.Snapshot{}
	r.Apply(context.Background(), snap, nil, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_NO_IDENTITY || !strings.Contains(snap.Findings[0].Message, "node's role is never used") {
		t.Errorf("%v %v", cr, snap.Findings)
	}
}

// check that a hung cloud API ends at the deadline, with what wasnt read marked not made, and the snapshot goes on
func TestInlineDeadline(t *testing.T) {
	f := newFake()
	f.hang = true
	r := awsReader(t, f, issuer)
	r.Timeout = 200 * time.Millisecond
	snap := &snapshotv1alpha1.Snapshot{}
	start := time.Now()
	r.Apply(context.Background(), snap, nil, Now)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	cr := snap.Inventory.CloudRead
	skipped := false
	for _, c := range cr.Calls {
		if c.Outcome == snapshotv1alpha1.CallOutcome_CALL_OUTCOME_SKIPPED {
			skipped = true
		}
	}
	if cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL || !skipped || !strings.Contains(snap.Findings[0].Message, "not made in time") {
		t.Errorf("state %v, calls %v, findings %v", cr.State, cr.Calls, snap.Findings)
	}
}

// check that a snapshot between reads applies the last read with its read time and makes no call, and that a full one after Every reads again
func TestInlineReplay(t *testing.T) {
	f := newFake()
	r := awsReader(t, f, issuer)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }
	first := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{}}
	r.Apply(context.Background(), first, nil, Now)
	made := f.calls.Load()
	now = now.Add(10 * time.Minute)
	second := &snapshotv1alpha1.Snapshot{Cluster: &snapshotv1alpha1.Cluster{}}
	r.Apply(context.Background(), second, nil, IfDue)
	if f.calls.Load() != made {
		t.Errorf("the replay made %d calls", f.calls.Load()-made)
	}
	if !second.Inventory.CloudRead.ReadAt.AsTime().Equal(first.Inventory.CloudRead.ReadAt.AsTime()) || len(second.Inventory.Aws.GetAddons()) != 1 ||
		second.Cluster.ProviderId != first.Cluster.ProviderId {
		t.Errorf("replay %v", second.Inventory)
	}
	if r.Due() {
		t.Error("due 10 minutes after a read")
	}
	now = now.Add(time.Hour)
	third := &snapshotv1alpha1.Snapshot{}
	r.Apply(context.Background(), third, nil, IfDue)
	if f.calls.Load() == made || !third.Inventory.CloudRead.ReadAt.AsTime().Equal(now) {
		t.Error("a full snapshot an hour later didn't read again")
	}
}

// check that the cache never keeps an add-on's configuration values, only that it has some
func TestCacheDropsAddonValues(t *testing.T) {
	c := &Cache{}
	f := newFake()
	cl := CacheAWS(awsinventory.Clients{EKS: f, IAM: f, EC2: f}, &Recorder{}, c)
	_, _ = cl.EKS.DescribeAddon(context.Background(), &eks.DescribeAddonInput{AddonName: aws.String("vpc-cni")})
	for _, v := range c.m {
		if d, ok := v.out.(*eks.DescribeAddonOutput); ok && strings.Contains(aws.ToString(d.Addon.ConfigurationValues), "abc") {
			t.Error("the cache kept the add-on's values")
		}
	}
}

// check that cloud reads off adds DISABLED and an information finding on a cloud cluster, and nothing on another
func TestDisabled(t *testing.T) {
	snap := &snapshotv1alpha1.Snapshot{}
	Disabled(snap, []string{"aws:///us-east-2a/i-0abc"})
	if snap.Inventory.CloudRead.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_DISABLED || codes(snap) != "UNREAD_CLOUD/INFO" {
		t.Errorf("%v %s", snap.Inventory, codes(snap))
	}
	snap = &snapshotv1alpha1.Snapshot{}
	Disabled(snap, []string{"kind://docker/kind/kind-control-plane"})
	if snap.Inventory != nil || len(snap.Findings) != 0 {
		t.Errorf("kind got %v", snap)
	}
}

// fakeARM answers ARM reads from paths, with the agent's identity holding the role given
func azureFake(role string, actions []string) *mapARM {
	const sub = "/subscriptions/00000000-0000-0000-0000-000000000000"
	cluster := sub + "/resourceGroups/acme/providers/Microsoft.ContainerService/managedClusters/shop"
	idPath := sub + "/resourceGroups/acme/providers/Microsoft.ManagedIdentity/userAssignedIdentities/sd-azure-cloudread-shop-id"
	acts, _ := json.Marshal(actions)
	return &mapARM{pages: map[string]string{
		cluster: `{"id":"` + cluster + `","location":"eastus","properties":{"nodeResourceGroup":"MC_acme_shop_eastus","oidcIssuerProfile":{"enabled":true,"issuerURL":"https://eastus.oic.prod-aks.azure.com/t/c/"}}}`,
		sub + "/providers/Microsoft.ManagedIdentity/userAssignedIdentities": `{"value":[{"id":"` + idPath + `","name":"sd-azure-cloudread-shop-id","properties":{"clientId":"11111111-1111-1111-1111-111111111111","principalId":"p1"}}]}`,
		idPath + "/federatedIdentityCredentials":                            `{"value":[]}`,
		sub + "/providers/Microsoft.Authorization/roleAssignments":          `{"value":[{"properties":{"roleDefinitionId":"/providers/Microsoft.Authorization/roleDefinitions/r1","scope":"` + sub + `"}}]}`,
		"/providers/Microsoft.Authorization/roleDefinitions/r1":             `{"properties":{"roleName":"` + role + `","permissions":[{"actions":` + string(acts) + `}]}}`,
	}}
}

// mapARM answers from a map of path without its query
type mapARM struct {
	pages map[string]string
	calls int
}

// Get answers the path, or ARM's 404
func (m *mapARM) Get(_ context.Context, path string, out any) error {
	m.calls++
	p, _, _ := strings.Cut(path, "?")
	body, ok := m.pages[p]
	if !ok {
		return &azureinventory.Error{Status: 404, Code: "NotFound"}
	}
	return json.Unmarshal([]byte(body), out)
}

// azureReader gives back an Inline reading the fake, the agent's token issued by iss
func azureReader(t *testing.T, arm *mapARM, iss string) *Inline {
	tok := token(t, iss)
	env := map[string]string{"AZURE_CLIENT_ID": "11111111-1111-1111-1111-111111111111", "AZURE_FEDERATED_TOKEN_FILE": tok}
	return &Inline{Provider: Azure, Cluster: Cluster{Name: "shop", ResourceGroup: "acme"}, Namespace: "setdrift", ServiceAccount: "setdrift-agent",
		Env: func(k string) string { return env[k] }, ConnectAzure: func(context.Context) (azureinventory.ARM, error) { return arm, nil }}
}

// the AKS nodes' provider ID
const aksNodeID = "azure:///subscriptions/00000000-0000-0000-0000-000000000000/resourceGroups/MC_acme_shop_eastus/providers/Microsoft.Compute/virtualMachineScaleSets/aks-pool-1/virtualMachines/0"

// check AKS: the custom role reads, Reader refuses, another cluster's issuer or node group stops it
func TestInlineAzure(t *testing.T) {
	const iss = "https://eastus.oic.prod-aks.azure.com/t/c/"
	snap := &snapshotv1alpha1.Snapshot{}
	azureReader(t, azureFake("sd-azure-cloudread-role", reads(Azure)), iss).Apply(context.Background(), snap, []string{aksNodeID}, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK || cr.Identity != "11111111-1111-1111-1111-111111111111" || snap.Inventory.Azure == nil {
		t.Errorf("custom role: %v", cr)
	}
	onceEach(t, snap.Inventory.CloudRead, "Microsoft.ContainerService/managedClusters/read", "Microsoft.Authorization/roleAssignments/read")
	snap = &snapshotv1alpha1.Snapshot{}
	azureReader(t, azureFake("Reader", []string{"*/read"}), iss).Apply(context.Background(), snap, []string{aksNodeID}, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS || snap.Inventory.Azure != nil {
		t.Errorf("Reader: %v", cr)
	}
	snap = &snapshotv1alpha1.Snapshot{}
	azureReader(t, azureFake("sd-azure-cloudread-role", reads(Azure)), "https://eastus.oic.prod-aks.azure.com/t/other/").Apply(context.Background(), snap, []string{aksNodeID}, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER {
		t.Errorf("issuer: %v", cr)
	}
	snap = &snapshotv1alpha1.Snapshot{}
	other := strings.Replace(aksNodeID, "MC_acme_shop_eastus", "MC_acme_other_eastus", 1)
	azureReader(t, azureFake("sd-azure-cloudread-role", reads(Azure)), iss).Apply(context.Background(), snap, []string{other}, Now)
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER {
		t.Errorf("node group: %v", cr)
	}
}

// mapGoogle answers Google calls from a map of method and URL
type mapGoogle struct{ pages map[string]string }

// Get answers the URL
func (m mapGoogle) Get(_ context.Context, u string, out any) error { return m.answer("GET "+u, out) }

// Post answers the URL
func (m mapGoogle) Post(_ context.Context, u string, _, out any) error {
	return m.answer("POST "+u, out)
}

// answer gives back the page or Google's 404
func (m mapGoogle) answer(key string, out any) error {
	body, ok := m.pages[key]
	if !ok {
		return &gcpinventory.Error{Code: 404, Status: "NOT_FOUND"}
	}
	return json.Unmarshal([]byte(body), out)
}

// gcpFake gives back a GKE cluster whose pool grants the agent the role given
func gcpFake(role string, perms []string) mapGoogle {
	c := gcpinventory.Cluster{Project: "example-project", Location: "us-central1", Name: "shop"}
	ps, _ := json.Marshal(perms)
	member := "principal://iam.googleapis.com/projects/0/locations/global/workloadIdentityPools/example-project.svc.id.goog/subject/ns/setdrift/sa/setdrift-agent"
	return mapGoogle{pages: map[string]string{
		"GET " + c.URL(): `{"location":"us-central1","workloadIdentityConfig":{"workloadPool":"example-project.svc.id.goog"}}`,
		"POST https://cloudresourcemanager.googleapis.com/v1/projects/example-project:getIamPolicy": `{"bindings":[{"role":"` + role + `","members":["` + member + `"]}]}`,
		"GET https://iam.googleapis.com/v1/" + role:                                                 `{"includedPermissions":` + string(ps) + `}`,
	}}
}

// check GKE: the custom role reads, roles/viewer refuses, another cluster's token stops it before any call
func TestInlineGCP(t *testing.T) {
	iss := "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/shop"
	reader := func(api mapGoogle, iss string) *Inline {
		return &Inline{Provider: GCP, TokenFile: token(t, iss), Cluster: Cluster{Name: "shop", Location: "us-central1", Project: "example-project"}, Namespace: "setdrift", ServiceAccount: "setdrift-agent",
			Env: func(string) string { return "" }, Metadata: nil,
			ConnectGoogle: func(context.Context, string) (gcpinventory.API, string, error) {
				return api, "example-project.svc.id.goog", nil
			}}
	}
	run := func(r *Inline) *snapshotv1alpha1.Snapshot {
		snap := &snapshotv1alpha1.Snapshot{}
		r.Apply(context.Background(), snap, []string{"gce://example-project/us-central1-a/gke-shop-1"}, Now)
		return snap
	}
	snap := run(reader(gcpFake("projects/example-project/roles/sd_gcp_cloudread_role", reads(GCP)), iss))
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK || snap.Inventory.Gcp == nil {
		t.Errorf("custom role: %v %v", cr, snap.Findings)
	}
	onceEach(t, snap.Inventory.CloudRead, "container.clusters.get", "resourcemanager.projects.getIamPolicy")
	snap = run(reader(gcpFake("roles/viewer", []string{"container.clusters.get"}), iss))
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS {
		t.Errorf("viewer: %v", cr)
	}
	other := "https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/other"
	snap = run(reader(gcpFake("roles/viewer", nil), other))
	if cr := snap.Inventory.CloudRead; cr.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER || len(cr.Calls) != 0 {
		t.Errorf("other cluster: %v", cr)
	}
}

// check that a call that fails for a reason other than time names its error, and never one with a credential's shape
func TestFailedNamesError(t *testing.T) {
	rd := &read{}
	rd.failed("sts:GetCallerIdentity", errors.New("dial tcp: lookup sts.us-east-1.amazonaws.com: no such host"))
	if rd.state != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNREACHABLE || !strings.Contains(rd.why, "no such host") || strings.Contains(rd.why, "in time") {
		t.Errorf("got %v, %q", rd.state, rd.why)
	}
	rd.failed("sts:GetCallerIdentity", errors.New("signing with AKIAIOSFODNN7EXAMPLE failed"))
	if strings.Contains(rd.why, "AKIA") || !strings.Contains(rd.why, "isn't shown") {
		t.Errorf("the reason shows a credential's shape: %q", rd.why)
	}
	rd.failed("eks:DescribeCluster", fmt.Errorf("reading: %w", context.DeadlineExceeded))
	if !strings.Contains(rd.why, "in time") {
		t.Errorf("a deadline gave %q", rd.why)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
