// the agent's inline cloud read, for the Standard install: the agent pod reads the cloud around its cluster on each full snapshot, through its own workload identity
// before anything else it proves the cloud's cluster is the one it runs in and checks its identity holds nothing on the must-not list, then reads what export --cloud reads
// the read has a deadline, cloud.timeout, and never blocks or delays a snapshot past it: what wasnt read in time is marked not made
// a snapshot between reads, like one after a change, applies the last read again from memory, with its read time, and makes no call

package cloudread

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/capability"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
	"setdrift.io/setdrift-engine/pkg/redact"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// DefaultTimeout is how long one cloud read may take, cloud.timeout's default
const DefaultTimeout = 60 * time.Second

// DefaultEvery is how often a full snapshot reads the cloud again, between reads a snapshot applies the last one
const DefaultEvery = time.Hour

// STS is the part of the STS client the read uses, GetCallerIdentity, which needs no permission
type STS interface {
	GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error)
}

// Inline reads the cloud from inside the agent, cmd/agent fills it from its flags
type Inline struct {
	// aws, azure or gcp
	Provider string
	// the cluster as the chart's values name it, the rest is found from the nodes and the token
	Cluster Cluster
	// the most one read takes, and how often a full snapshot reads again
	Timeout, Every time.Duration
	// the agent's own S3 destination, whose upload is the one write its identity may hold
	S3 S3Allow
	// the agent's namespace and ServiceAccount, which the cloud identity trusts
	Namespace, ServiceAccount string
	// reads the environment the workload identity webhook or agent fills, os.Getenv outside tests
	Env Env
	// the pod's own ServiceAccount token, whose issuer proves the cluster, DefaultTokenFile when empty
	TokenFile string
	// reads the GKE metadata server, GKEMetadata outside tests
	Metadata Metadata
	Log      *slog.Logger
	// the clock, time.Now outside tests
	Now func() time.Time

	// connect each cloud, a test passes fakes, nil uses the real clouds
	ConnectAWS    func(ctx context.Context, region string) (awsinventory.Clients, STS, error)
	ConnectAzure  func(ctx context.Context) (azureinventory.ARM, error)
	ConnectGoogle func(ctx context.Context, project string) (gcpinventory.API, string, error)

	mu sync.Mutex
	// the last live read, nil before the first
	last *lastRead
}

// lastRead is a live read kept for the snapshots before the next one
type lastRead struct {
	at time.Time
	// the read's answers, to apply again
	cache *Cache
	// the cluster the read found
	cluster Cluster
	// how the read went and the findings it gave
	result   *snapshotv1alpha1.CloudRead
	findings []*snapshotv1alpha1.Finding
	// whether the read got as far as the inventory read, only then is there something to apply again
	collected bool
}

// read is one live read in progress
type read struct {
	r     *Inline
	rec   *Recorder
	cache *Cache
	// the token's issuer, empty when it cant be read
	iss string
	// what the read found
	cluster  Cluster
	identity string
	// the cluster's issuer as the cloud gives it
	issuer string
	state  snapshotv1alpha1.CloudReadState
	// the sentence for a state that needs one, and its fix
	why string
	acc Access
	// whether the inventory read ran
	collected bool
}

// When says whether a snapshot reads the cloud live or applies the last read
type When int

const (
	// Replay applies the last read, for a snapshot after a change
	Replay When = iota
	// IfDue reads live when the last read is older than Every, for a timed snapshot
	IfDue
	// Now reads live, for the first snapshot and one ingest asked for
	Now
)

// Apply takes the snapshot, the nodes' provider IDs and when to read live, and adds the cloud read to it
// with no read yet it always reads live, otherwise when says, and the last read is applied again when it doesnt read
// it never gives back an error, every way a read goes short is in the snapshot's cloud_read and an UNREAD_CLOUD finding
func (r *Inline) Apply(ctx context.Context, snap *snapshotv1alpha1.Snapshot, providerIDs []string, when When) {
	now := r.now()
	r.mu.Lock()
	last := r.last
	r.mu.Unlock()
	// checking if this snapshot reads live, when there was no read yet, its asked to, or its due and the last read is old
	if last == nil || when == Now || when == IfDue && now.Sub(last.at) >= r.every() {
		last = r.live(ctx, snap, providerIDs, now)
		r.mu.Lock()
		r.last = last
		r.mu.Unlock()
	} else {
		// invoking replay to apply the last read again, its defined below
		r.replay(ctx, snap, last)
	}
	if snap.Inventory == nil {
		snap.Inventory = &snapshotv1alpha1.Inventory{}
	}
	snap.Inventory.CloudRead = proto.CloneOf(last.result)
	// going through the read's findings, each a copy so a later change to the snapshot never reaches the kept read
	for _, f := range last.findings {
		snap.Findings = append(snap.Findings, proto.CloneOf(f))
	}
	// invoking Scrub to drop any too long or credential-shaped value before the snapshot is signed, its defined in scrub.go
	Scrub(snap)
}

// Due tells if the next full snapshot reads the cloud live
func (r *Inline) Due() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last == nil || r.now().Sub(r.last.at) >= r.every()
}

// now gives back the time, from Now when set
func (r *Inline) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// every gives back how often the cloud is read again
func (r *Inline) every() time.Duration {
	if r.Every > 0 {
		return r.Every
	}
	return DefaultEvery
}

// live reads the cloud now, within Timeout, into snap, and gives back the read to keep
func (r *Inline) live(ctx context.Context, snap *snapshotv1alpha1.Snapshot, providerIDs []string, now time.Time) *lastRead {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	env := r.Env
	rd := &read{r: r, rec: &Recorder{}, cache: &Cache{}, iss: Issuer(tokenFile(env, r.TokenFile)), cluster: r.Cluster}
	start := time.Now()
	// checking which cloud to read, each its own way
	switch r.Provider {
	case AWS:
		rd.aws(ctx, snap)
	case Azure:
		rd.azure(ctx, snap, providerIDs)
	case GCP:
		rd.gcp(ctx, snap, providerIDs)
	default:
		rd.state, rd.why = snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, "cloud.provider must be aws, azure or gcp"
	}
	// checking if the read ran out of time, if so every permission no call was made for is marked not made
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		rd.rec.SkipUnmade(reads(r.Provider))
	}
	// invoking finish for the cloud read and its findings, its defined below
	res, findings := rd.finish(now)
	if r.Log != nil {
		r.Log.Info("cloud read", "cloud", r.Provider, "state", strings.TrimPrefix(res.State.String(), "CLOUD_READ_STATE_"), "calls", calls(res),
			"seconds", time.Since(start).Seconds(), "why", rd.why)
	}
	return &lastRead{at: now, cache: rd.cache, cluster: rd.cluster, result: res, findings: findings, collected: rd.collected}
}

// calls counts a read's calls
func calls(res *snapshotv1alpha1.CloudRead) int32 {
	var n int32
	for _, c := range res.Calls {
		n += c.Count
	}
	return n
}

// reads gives back a cloud's read set
func reads(cloud string) []string {
	switch cloud {
	case AWS:
		return awsinventory.Reads()
	case Azure:
		return azureinventory.Reads()
	case GCP:
		return gcpinventory.Reads()
	}
	return nil
}

// replay applies the last read again to snap, from its answers alone, making no call
func (r *Inline) replay(ctx context.Context, snap *snapshotv1alpha1.Snapshot, last *lastRead) {
	if !last.collected {
		return
	}
	cl := last.cluster
	// checking which cloud it was, and invoking its Collect against the kept answers
	switch r.Provider {
	case AWS:
		_ = awsinventory.Collect(ctx, ReplayAWS(last.cache), cl.Name, cl.Location, snap)
	case Azure:
		_ = azureinventory.Collect(ctx, ReplayARM(last.cache), azureCluster(cl), snap)
	case GCP:
		_ = gcpinventory.Collect(ctx, ReplayGoogle(last.cache), gcpinventory.Cluster{Project: cl.Project, Location: cl.Location, Name: cl.Name}, snap)
	}
}

// azureCluster gives back the cluster as azureinventory names it, the node group goes in Location's place only for the read, so its left empty here
func azureCluster(cl Cluster) azureinventory.Cluster {
	return azureinventory.Cluster{Subscription: cl.Project, ResourceGroup: cl.ResourceGroup, Name: cl.Name}
}

// stop sets a state that ends the read, with its sentence
func (rd *read) stop(state snapshotv1alpha1.CloudReadState, why string) {
	rd.state, rd.why = state, why
}

// failed takes the error a read step gave back and sets the state it means, no identity, the cloud out of reach or a partial read
func (rd *read) failed(step string, err error) {
	var noID *NoIdentityError
	// checking what kind of failure it is
	switch o := classify(err); {
	case errors.As(err, &noID):
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_NO_IDENTITY, noID.Reason)
	case o == Skipped:
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNREACHABLE, step+": the cloud's API didn't answer in time; check the agent's egress to the cloud's APIs, or set cloud.egress.cidrs")
	case o == Failed:
		// invoking errorText for what went wrong, its defined below
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNREACHABLE, step+" failed ("+errorText(err)+"); check the cloud identity's trust and the agent's egress to the cloud's APIs")
	case o == NotFound:
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, step+": the cloud has no such cluster; check cloud.cluster, cloud.location, cloud.project and cloud.resourceGroup")
	default:
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL, step+": the cloud refused it, so nothing more was read")
	}
}

// errorText gives back an error's text for a finding, cut to 300 bytes, or only that it failed when the text has a credential's shape
func errorText(err error) string {
	s := err.Error()
	if redact.HasCredential(s) {
		return "its error held a credential's shape, so it isn't shown"
	}
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// aws reads EKS: the caller, the cluster and the agent's own role first, then everything export --cloud reads
func (rd *read) aws(ctx context.Context, snap *snapshotv1alpha1.Snapshot) {
	r := rd.r
	cl := &rd.cluster
	// checking if the region is unknown, if so the token's issuer names it, oidc.eks.<region>.amazonaws.com
	if cl.Location == "" {
		cl.Location = eksRegion(rd.iss)
	}
	if err := missing("EKS", Values, "", setting{Values.Cluster, cl.Name}, setting{Values.Location, cl.Location}); err != nil {
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, err.Error())
		return
	}
	connect := r.ConnectAWS
	if connect == nil {
		connect = r.connectAWS
	}
	raw, st, err := connect(ctx, cl.Location)
	if err != nil {
		rd.failed("signing in to AWS", err)
		return
	}
	c := CacheAWS(raw, rd.rec, rd.cache)
	who, err := st.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		rd.failed("sts:GetCallerIdentity", err)
		return
	}
	account := aws.ToString(who.Account)
	// invoking roleARN for the role the session is of, its defined below
	role := roleARN(aws.ToString(who.Arn))
	rd.identity = role
	dc, err := c.EKS.DescribeCluster(ctx, &eks.DescribeClusterInput{Name: aws.String(cl.Name)})
	if err != nil {
		rd.failed("eks:DescribeCluster "+cl.Name+" in "+cl.Location, err)
		return
	}
	cl.Project = arnAccount(aws.ToString(dc.Cluster.Arn))
	issuer := ""
	if dc.Cluster.Identity != nil && dc.Cluster.Identity.Oidc != nil {
		issuer = aws.ToString(dc.Cluster.Identity.Oidc.Issuer)
	}
	rd.issuer = issuer
	// checking the cluster is this one, by its issuer and its account, before anything more is read
	switch {
	case cl.Project != account:
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, fmt.Sprintf("EKS cluster %s is in account %s, the agent's identity in %s", cl.Name, cl.Project, account))
		return
	case strings.HasPrefix(rd.iss, "https://oidc.eks.") && issuer != "" && !sameIssuer(rd.iss, issuer):
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, fmt.Sprintf("EKS cluster %s has the OIDC issuer %s, the agent's token was issued by %s", cl.Name, issuer, rd.iss))
		return
	case !strings.HasPrefix(rd.iss, "https://oidc.eks.") || issuer == "":
		rd.note("the cluster was matched by account and name only, its OIDC issuer couldn't be compared")
	}
	// reading the agent's own role and checking it, invoking awsinventory.ReadRoles and CheckAWS, theyre defined in pkg/awsinventory and access.go
	roles, errs := awsinventory.ReadRoles(ctx, c.IAM, account, []string{role})
	if len(roles) == 0 {
		rd.acc.Unchecked = "the agent's own role couldn't be read (" + strings.Join(errs, "; ") + "), so its policies weren't checked"
	} else if rd.acc = CheckAWS(roles[0], r.S3); len(rd.acc.Refused) > 0 {
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS, "")
		return
	}
	rd.collected = true
	// invoking awsinventory.Collect for everything export --cloud reads, its defined in pkg/awsinventory/awsinventory.go
	if err := awsinventory.Collect(ctx, c, cl.Name, cl.Location, snap); err != nil && ctx.Err() == nil {
		rd.failed("reading EKS", err)
	}
}

// connectAWS signs in through Pod Identity or IRSA and gives back the clients, invoking AWSConfig, its defined in identity.go
func (r *Inline) connectAWS(ctx context.Context, region string) (awsinventory.Clients, STS, error) {
	cfg, path, err := AWSConfig(ctx, region, r.Env)
	if err != nil {
		return awsinventory.Clients{}, nil, err
	}
	// signing in now, so a token the cloud refuses is named as the identity's problem, invoking signIn, its defined in identity.go
	fix := "the Pod Identity association names " + r.Namespace + "/" + r.ServiceAccount + " and the role trusts pods.eks.amazonaws.com"
	if path == "irsa" {
		fix = "the role's trust policy names this cluster's OIDC provider and system:serviceaccount:" + r.Namespace + ":" + r.ServiceAccount
	}
	if err := signIn(ctx, "AWS", fix, func(ctx context.Context) error { _, err := cfg.Credentials.Retrieve(ctx); return err }); err != nil {
		return awsinventory.Clients{}, nil, err
	}
	return awsinventory.Clients{EKS: eks.NewFromConfig(cfg), IAM: iam.NewFromConfig(cfg), EC2: ec2.NewFromConfig(cfg)}, sts.NewFromConfig(cfg), nil
}

// roleARN takes the caller's ARN and gives back its role's, arn:aws:sts::<account>:assumed-role/<role>/<session> becomes arn:aws:iam::<account>:role/<role>
func roleARN(caller string) string {
	parts := strings.SplitN(caller, ":", 6)
	// checking if its an assumed role, anything else is kept as it is
	if len(parts) != 6 || parts[2] != "sts" || !strings.HasPrefix(parts[5], "assumed-role/") {
		return caller
	}
	name := strings.Split(strings.TrimPrefix(parts[5], "assumed-role/"), "/")[0]
	return "arn:" + parts[1] + ":iam::" + parts[4] + ":role/" + name
}

// arnAccount gives back an ARN's account, empty when it isnt one
func arnAccount(arn string) string {
	if parts := strings.SplitN(arn, ":", 6); len(parts) == 6 && parts[0] == "arn" {
		return parts[4]
	}
	return ""
}

// note logs a gap that doesnt stop the read
func (rd *read) note(msg string) {
	if rd.r.Log != nil {
		rd.r.Log.Warn("cloud read", "note", msg)
	}
}

// own gives back a snapshot holding only the agent's own ServiceAccount, with the annotation its cloud identity goes by, for a first read of just its own grants
func (rd *read) own(cloud, value string) *snapshotv1alpha1.Snapshot {
	ann := ""
	if value != "" {
		ann = fmt.Sprintf(`,"annotations":{%q:%q}`, capability.IdentityAnnotation(cloud), value)
	}
	manifest := fmt.Sprintf(`{"metadata":{"name":%q,"namespace":%q%s}}`, rd.r.ServiceAccount, rd.r.Namespace, ann)
	return &snapshotv1alpha1.Snapshot{Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ServiceAccount",
		Namespace: rd.r.Namespace, Name: rd.r.ServiceAccount, ManifestJson: manifest}}}
}

// azure reads AKS: the cluster and the agent's own identity first, then everything export --cloud reads
func (rd *read) azure(ctx context.Context, snap *snapshotv1alpha1.Snapshot, providerIDs []string) {
	r := rd.r
	connect := r.ConnectAzure
	if connect == nil {
		connect = r.connectAzure
	}
	raw, err := connect(ctx)
	if err != nil {
		rd.failed("signing in to Azure", err)
		return
	}
	clientID := r.Env("AZURE_CLIENT_ID")
	rd.identity = clientID
	arm := CacheARM(raw, rd.rec, rd.cache)
	// invoking AKS and FindAKS to find the cluster from the values and the nodes, theyre defined in discover.go
	cl, nodeGroup := AKS(rd.cluster, func() []string { return providerIDs })
	// checking if the values leave the cluster unknown, if so Azure is asked which cluster keeps the nodes, which needs the cluster read at subscription scope
	// the location matters only for that, the cluster's path doesnt name it
	if cl.Name == "" || cl.ResourceGroup == "" || cl.Project == "" {
		cl, err = FindAKS(ctx, arm, cl, nodeGroup, "", Values)
		if err != nil {
			rd.cluster = cl
			rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, err.Error())
			return
		}
	}
	rd.cluster = cl
	c := azureinventory.Cluster{Subscription: cl.Project, ResourceGroup: cl.ResourceGroup, Name: cl.Name}
	// reading the cluster and the agent's own identity, its grants, before anything else
	probe := rd.own(capability.Azure, clientID)
	if err := azureinventory.Collect(ctx, arm, c, probe); err != nil {
		rd.failed("reading AKS cluster "+cl.Name, err)
		return
	}
	pa := probe.Inventory.Azure
	rd.cluster.Location, rd.issuer = pa.Location, pa.OidcIssuer
	// checking the cluster is this one, by the nodes' resource group and the issuer
	switch {
	case nodeGroup != "" && !strings.EqualFold(pa.NodeResourceGroup, nodeGroup):
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, fmt.Sprintf("AKS cluster %s keeps its nodes in %s, the agent's nodes are in %s", cl.Name, pa.NodeResourceGroup, nodeGroup))
		return
	case rd.iss != "" && pa.OidcIssuer != "" && !sameIssuer(rd.iss, pa.OidcIssuer):
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, fmt.Sprintf("AKS cluster %s has the OIDC issuer %s, the agent's token was issued by %s", cl.Name, pa.OidcIssuer, rd.iss))
		return
	case rd.iss == "" || pa.OidcIssuer == "":
		rd.note("the cluster was matched by subscription and node resource group only, its OIDC issuer couldn't be compared")
	}
	var mine *snapshotv1alpha1.ManagedIdentity
	// going through the identities read for the agent's own
	for _, mi := range pa.ManagedIdentities {
		if strings.EqualFold(mi.ClientId, clientID) {
			mine = mi
		}
	}
	// checking if the agent's identity was found, its grants are checked, else the gap is named
	if mine == nil {
		rd.acc.Unchecked = "the agent's own managed identity wasn't found in the subscription, so its role assignments weren't checked"
	} else if rd.acc = CheckAzure(mine.RoleAssignments, clientID); len(rd.acc.Refused) > 0 {
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS, "")
		return
	}
	rd.collected = true
	// invoking azureinventory.Collect for everything export --cloud reads, its defined in pkg/azureinventory/azureinventory.go
	if err := azureinventory.Collect(ctx, arm, c, snap); err != nil && ctx.Err() == nil {
		rd.failed("reading AKS", err)
	}
}

// connectAzure signs in through Entra Workload ID, invoking AzureCredential, its defined in identity.go
func (r *Inline) connectAzure(ctx context.Context) (azureinventory.ARM, error) {
	cred, err := AzureCredential(r.Env)
	if err != nil {
		return nil, err
	}
	fix := "the managed identity's federated credential names this cluster's issuer and system:serviceaccount:" + r.Namespace + ":" + r.ServiceAccount
	if err := signIn(ctx, "Entra ID", fix, func(ctx context.Context) error {
		_, err := cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{"https://management.azure.com/.default"}})
		return err
	}); err != nil {
		return nil, err
	}
	return azureinventory.NewARM(cred), nil
}

// gcp reads GKE: the token's issuer and the agent's own grants first, then everything export --cloud reads
func (rd *read) gcp(ctx context.Context, snap *snapshotv1alpha1.Snapshot, providerIDs []string) {
	r := rd.r
	// invoking GKE to find the cluster from the values and the nodes, its defined in discover.go
	cl, err := GKE(rd.cluster, "", "", func() []string { return providerIDs }, Values)
	rd.cluster = cl
	if err != nil {
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, err.Error())
		return
	}
	c := gcpinventory.Cluster{Project: cl.Project, Location: cl.Location, Name: cl.Name}
	rd.issuer = c.URL()
	// checking the token was issued by this cluster, its issuer is the cluster's own URL, before any call
	// a token whose issuer isnt in GKE's form cant be compared, so the project check below decides
	gkeIss := strings.HasPrefix(rd.iss, "https://container.googleapis.com/")
	if gkeIss && !sameIssuer(rd.iss, c.URL()) {
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, fmt.Sprintf("the agent's token was issued by %s, not GKE cluster %s", rd.iss, c.URL()))
		return
	}
	// checking the nodes are in the project named, when they name one
	for _, id := range providerIDs {
		if rest, ok := strings.CutPrefix(id, "gce://"); ok {
			if p, _, _ := strings.Cut(rest, "/"); p != cl.Project {
				rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_WRONG_CLUSTER, fmt.Sprintf("the agent's nodes are in project %s, not %s", p, cl.Project))
				return
			}
			break
		}
	}
	if !gkeIss {
		rd.note("the cluster was matched by project and name only, the token's issuer couldn't be compared")
	}
	connect := r.ConnectGoogle
	if connect == nil {
		connect = r.connectGoogle
	}
	raw, who, err := connect(ctx, cl.Project)
	if err != nil {
		rd.failed("signing in to Google Cloud", err)
		return
	}
	rd.identity = who
	api := CacheGoogle(raw, rd.rec, rd.cache)
	account := ""
	if strings.HasSuffix(who, ".iam.gserviceaccount.com") {
		account = who
	}
	// reading the cluster and the agent's own grants before anything else
	probe := rd.own(capability.GCP, account)
	if err := gcpinventory.Collect(ctx, api, c, probe); err != nil {
		rd.failed("reading GKE cluster "+cl.Name, err)
		return
	}
	pg := probe.Inventory.Gcp
	// invoking ownRoles for the roles bound to the agent, its defined below
	bound, member := rd.ownRoles(pg, account)
	perms := map[string][]string{}
	for _, role := range pg.Roles {
		perms[role.Name] = role.Permissions
	}
	if rd.acc = CheckGCP(bound, perms, cl.Project, member); len(rd.acc.Refused) > 0 {
		rd.stop(snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS, "")
		return
	}
	rd.collected = true
	// invoking gcpinventory.Collect for everything export --cloud reads, its defined in pkg/gcpinventory/gcpinventory.go
	if err := gcpinventory.Collect(ctx, api, c, snap); err != nil && ctx.Err() == nil {
		rd.failed("reading GKE", err)
	}
}

// ownRoles takes the probe's inventory and the Google service account the agent reads as, empty for a direct grant, and gives back the roles bound to the agent and the member to name
func (rd *read) ownRoles(pg *snapshotv1alpha1.GcpInventory, account string) ([]string, string) {
	r := rd.r
	var bound []string
	add := func(role string) {
		name, _, _ := strings.Cut(role, " (when ")
		if !slices.Contains(bound, name) {
			bound = append(bound, name)
		}
	}
	// checking if its a Google service account, if so its project roles are the agent's
	if account != "" {
		for _, ga := range pg.GoogleServiceAccounts {
			if ga.Email == account {
				for _, role := range ga.ProjectRoles {
					add(role)
				}
			}
		}
		return bound, "serviceAccount:" + account
	}
	// going through the pool's direct grants for those to the agent's ServiceAccount or its whole namespace
	for _, g := range pg.DirectGrants {
		if g.ServiceAccount == r.Namespace+"/"+r.ServiceAccount || g.ServiceAccount == r.Namespace+"/*" {
			add(g.Role)
		}
	}
	return bound, "principal://iam.googleapis.com/projects/<project-number>/locations/global/workloadIdentityPools/" + pg.WorkloadPool +
		"/subject/ns/" + r.Namespace + "/sa/" + r.ServiceAccount
}

// connectGoogle takes the tokens from the GKE metadata server once it's shown they're the workload's, invoking GoogleTokens, its defined in identity.go
func (r *Inline) connectGoogle(ctx context.Context, project string) (gcpinventory.API, string, error) {
	md := r.Metadata
	if md == nil {
		md = GKEMetadata()
	}
	ts, who, err := GoogleTokens(ctx, project, "", md)
	if err != nil {
		return nil, "", err
	}
	fix := "Workload Identity is on for the cluster and its node pool, and the project grants principal://.../subject/ns/" + r.Namespace + "/sa/" + r.ServiceAccount
	if err := signIn(ctx, "Google Cloud", fix, func(context.Context) error { _, err := ts.Token(); return err }); err != nil {
		return nil, "", err
	}
	return gcpinventory.NewAPI(ts), who, nil
}

// finish gives back the read's cloud_read and the findings it gives, an UNREAD_CLOUD for any read that went short and a CLOUD_EXTRA_ACCESS for grants beyond the read set
func (rd *read) finish(now time.Time) (*snapshotv1alpha1.CloudRead, []*snapshotv1alpha1.Finding) {
	calls := rd.rec.Proto()
	res := &snapshotv1alpha1.CloudRead{Reader: ReaderAgent, ReadAt: timestamppb.New(now), Cloud: rd.r.Provider, Identity: rd.identity,
		State: rd.state, Calls: calls, ExtraAccess: rd.acc.Extra,
		Cluster: &snapshotv1alpha1.CloudCluster{Name: rd.cluster.Name, Location: rd.cluster.Location, Account: rd.cluster.Project, Issuer: rd.issuer}}
	// checking if no step set the state, if so the calls say how it went
	if res.State == snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNSPECIFIED {
		res.State = State(calls)
	}
	var findings []*snapshotv1alpha1.Finding
	// invoking message for the state's sentence, its defined below
	if res.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_OK {
		sev := snapshotv1alpha1.Severity_SEVERITY_WARNING
		if res.State == snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS {
			sev = snapshotv1alpha1.Severity_SEVERITY_ERROR
		}
		findings = append(findings, &snapshotv1alpha1.Finding{Severity: sev, Code: CodeUnreadCloud, Message: rd.message(res)})
	}
	// checking if the identity holds more than the read set, or theres a part the check couldnt see
	if len(rd.acc.Extra) > 0 {
		findings = append(findings, &snapshotv1alpha1.Finding{Severity: snapshotv1alpha1.Severity_SEVERITY_WARNING, Code: CodeCloudExtraAccess,
			Message: "the cloud identity can also " + strings.Join(rd.acc.Extra, ", ") + ", beyond what SetDrift reads; remove them to keep it to the read set." + unchecked(rd.acc)})
	} else if rd.acc.Unchecked != "" && res.State != snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS {
		findings = append(findings, &snapshotv1alpha1.Finding{Severity: snapshotv1alpha1.Severity_SEVERITY_INFO, Code: CodeCloudExtraAccess,
			Message: "not checked: " + rd.acc.Unchecked})
	}
	return res, findings
}

// unchecked gives back the sentence naming what the check couldnt see, empty when there's none
func unchecked(acc Access) string {
	if acc.Unchecked == "" {
		return ""
	}
	return " Not checked: " + acc.Unchecked + "."
}

// message gives back the plain sentence for a read that went short, and what to do
func (rd *read) message(res *snapshotv1alpha1.CloudRead) string {
	// checking the state
	switch res.State {
	case snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_REFUSED_EXTRA_ACCESS:
		return "the cloud read stopped and read nothing: its identity holds access SetDrift must not have. " + strings.Join(rd.acc.Refused, ". ") +
			". There's no setting to turn this off." + unchecked(rd.acc)
	case snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_PARTIAL, snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_UNREACHABLE:
		var short []string
		read := 0
		all := reads(rd.r.Provider)
		// going through the read set, naming each permission that went short and how
		for _, p := range all {
			ok := rd.rec.Has(p, Read) || rd.rec.Has(p, NotFound)
			if ok {
				read++
			}
			for _, o := range []struct {
				o    Outcome
				what string
			}{{Denied, "denied"}, {Throttled, "throttled"}, {Skipped, "not made in time"}, {Failed, "failed"}} {
				if rd.rec.Has(p, o.o) {
					short = append(short, p+" "+o.what)
				}
			}
		}
		msg := fmt.Sprintf("read %d of %d permissions", read, len(all))
		if len(short) > 0 {
			msg += ": " + strings.Join(short, ", ")
		}
		if rd.why != "" {
			msg += "; " + rd.why
		}
		return msg
	}
	return rd.why
}

// Disabled takes the snapshot and the nodes' provider IDs, and on a cluster the nodes show is EKS, AKS or GKE adds a cloud_read saying cloud reads are off, and an optional finding
// declining is a choice, so the finding is information, not a warning
func Disabled(snap *snapshotv1alpha1.Snapshot, providerIDs []string) {
	cloud := ""
	// going through the provider ids for the first that names a cloud SetDrift reads
	for _, id := range providerIDs {
		switch {
		case strings.HasPrefix(id, "aws://"):
			cloud = AWS
		case strings.HasPrefix(id, "azure://"):
			cloud = Azure
		case strings.HasPrefix(id, "gce://"):
			cloud = GCP
		}
		if cloud != "" {
			break
		}
	}
	if cloud == "" {
		return
	}
	if snap.Inventory == nil {
		snap.Inventory = &snapshotv1alpha1.Inventory{}
	}
	snap.Inventory.CloudRead = &snapshotv1alpha1.CloudRead{Reader: ReaderAgent, Cloud: cloud, State: snapshotv1alpha1.CloudReadState_CLOUD_READ_STATE_DISABLED}
	snap.Findings = append(snap.Findings, &snapshotv1alpha1.Finding{Severity: snapshotv1alpha1.Severity_SEVERITY_INFO, Code: CodeUnreadCloud,
		Message: "cloud reads are off, so the cloud's side of this cluster (its identities, add-ons, volumes and network) isn't read; turn them on with cloud.enabled"})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
