// records each cloud call's outcome by the permission it needs, so a read says exactly which permissions worked, were refused or were throttled
// the recorder wraps the clients each inventory package reads with, so the inventory code is unchanged and every call it makes is counted

package cloudread

import (
	"context"
	"errors"
	"maps"
	"net"
	"slices"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/smithy-go"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
)

// Outcome is how one call went
type Outcome int

// the outcomes, in the order a record lists them for one permission
const (
	// Read is a call the cloud answered
	Read Outcome = iota + 1
	// Denied is a call the cloud refused for want of the permission
	Denied
	// Throttled is a call the cloud refused for its rate limit, after the retries
	Throttled
	// NotFound is a call for something that doesnt exist, like a role a ServiceAccount names that was deleted
	NotFound
	// Skipped is a call not made, the read ran out of time first
	Skipped
	// Failed is a call that got no answer, like a dropped connection, or an answer that isnt one of the above
	Failed
)

// Call is the count of one permission's calls with one outcome
type Call struct {
	Permission string
	Outcome    Outcome
	Count      int32
}

// Recorder counts calls by permission and outcome, safe for use from several goroutines
type Recorder struct {
	mu sync.Mutex
	n  map[string]map[Outcome]int32
}

// Record takes the permission a call needed and its error, nil for a call that was answered, and counts it
// classify names each cloud's errors, its defined below
func (r *Recorder) Record(permission string, err error) {
	r.add(permission, classify(err), 1)
}

// add counts n calls of one permission with one outcome
func (r *Recorder) add(permission string, o Outcome, n int32) {
	// checking if theres a recorder, a replay has none
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n == nil {
		r.n = map[string]map[Outcome]int32{}
	}
	if r.n[permission] == nil {
		r.n[permission] = map[Outcome]int32{}
	}
	r.n[permission][o] += n
}

// SkipUnmade takes every permission the read could need and records one Skipped call for each that has no call yet, for a read that ran out of time
func (r *Recorder) SkipUnmade(permissions []string) {
	// going through the permissions, adding the ones no call was made for
	for _, p := range permissions {
		r.mu.Lock()
		_, made := r.n[p]
		r.mu.Unlock()
		if !made {
			r.add(p, Skipped, 1)
		}
	}
}

// Calls gives back the counts, sorted by permission, then outcome
func (r *Recorder) Calls() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Call
	// going through the permissions in order, and each one's outcomes in order
	for _, p := range slices.Sorted(maps.Keys(r.n)) {
		for _, o := range slices.Sorted(maps.Keys(r.n[p])) {
			out = append(out, Call{Permission: p, Outcome: o, Count: r.n[p][o]})
		}
	}
	return out
}

// Has tells if any call of the permission had the outcome
func (r *Recorder) Has(permission string, o Outcome) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n[permission][o] > 0
}

// classify takes a call's error and gives back its outcome, by the HTTP status or error code each cloud gives
func classify(err error) Outcome {
	if err == nil {
		return Read
	}
	// checking if the read ran out of time or was stopped, if so the call counts as not made
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return Skipped
	}
	var api smithy.APIError
	var arm *azureinventory.Error
	var gcp *gcpinventory.Error
	var netErr net.Error
	// checking which cloud's error it is
	switch {
	case errors.As(err, &api):
		return awsOutcome(api.ErrorCode())
	case errors.As(err, &arm):
		return statusOutcome(arm.Status)
	case errors.As(err, &gcp):
		return statusOutcome(gcp.Code)
	case errors.As(err, &netErr) && netErr.Timeout():
		return Skipped
	}
	return Failed
}

// awsOutcome takes an AWS error code and gives back its outcome
func awsOutcome(code string) Outcome {
	// checking the codes EKS, IAM and EC2 give for each outcome
	switch {
	case code == "AccessDenied", code == "AccessDeniedException", code == "UnauthorizedOperation", code == "UnauthorizedException":
		return Denied
	case code == "Throttling", code == "ThrottlingException", code == "RequestLimitExceeded", code == "TooManyRequestsException", code == "RequestThrottled":
		return Throttled
	case code == "NoSuchEntity", code == "ResourceNotFoundException", code == "NotFoundException", strings.HasSuffix(code, ".NotFound"):
		return NotFound
	}
	return Failed
}

// statusOutcome takes an HTTP status from ARM or Google and gives back its outcome
func statusOutcome(status int) Outcome {
	// checking the status
	switch status {
	case 401, 403:
		return Denied
	case 429:
		return Throttled
	case 404:
		return NotFound
	}
	return Failed
}

// RecordAWS takes the AWS clients and a recorder, and gives back clients that count every call by its IAM action
func RecordAWS(c awsinventory.Clients, r *Recorder) awsinventory.Clients { return CacheAWS(c, r, nil) }

// CacheAWS is RecordAWS keeping each answer in cache too, so ReplayAWS can apply the same read again without a call
func CacheAWS(c awsinventory.Clients, r *Recorder, cache *Cache) awsinventory.Clients {
	w := wrap{r: r, cache: cache}
	return awsinventory.Clients{EKS: awsEKS{c.EKS, w}, IAM: awsIAM{c.IAM, w}, EC2: awsEC2{c.EC2, w}}
}

// ReplayAWS gives back clients that answer each call from cache and make none, a call cache doesnt hold gives back ErrNotCached
func ReplayAWS(cache *Cache) awsinventory.Clients {
	w := wrap{cache: cache, replay: true}
	return awsinventory.Clients{EKS: awsEKS{nil, w}, IAM: awsIAM{nil, w}, EC2: awsEC2{nil, w}}
}

// awsEKS counts the EKS calls
type awsEKS struct {
	c awsinventory.EKS
	w wrap
}

// DescribeCluster makes the call and counts it
func (a awsEKS) DescribeCluster(ctx context.Context, in *eks.DescribeClusterInput, o ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	return do(a.w, "eks:DescribeCluster", in, func() (*eks.DescribeClusterOutput, error) { return a.c.DescribeCluster(ctx, in, o...) })
}

// ListPodIdentityAssociations makes the call and counts it
func (a awsEKS) ListPodIdentityAssociations(ctx context.Context, in *eks.ListPodIdentityAssociationsInput, o ...func(*eks.Options)) (*eks.ListPodIdentityAssociationsOutput, error) {
	return do(a.w, "eks:ListPodIdentityAssociations", in, func() (*eks.ListPodIdentityAssociationsOutput, error) {
		return a.c.ListPodIdentityAssociations(ctx, in, o...)
	})
}

// DescribePodIdentityAssociation makes the call and counts it
func (a awsEKS) DescribePodIdentityAssociation(ctx context.Context, in *eks.DescribePodIdentityAssociationInput, o ...func(*eks.Options)) (*eks.DescribePodIdentityAssociationOutput, error) {
	return do(a.w, "eks:DescribePodIdentityAssociation", in, func() (*eks.DescribePodIdentityAssociationOutput, error) {
		return a.c.DescribePodIdentityAssociation(ctx, in, o...)
	})
}

// ListAccessEntries makes the call and counts it
func (a awsEKS) ListAccessEntries(ctx context.Context, in *eks.ListAccessEntriesInput, o ...func(*eks.Options)) (*eks.ListAccessEntriesOutput, error) {
	return do(a.w, "eks:ListAccessEntries", in, func() (*eks.ListAccessEntriesOutput, error) { return a.c.ListAccessEntries(ctx, in, o...) })
}

// DescribeAccessEntry makes the call and counts it
func (a awsEKS) DescribeAccessEntry(ctx context.Context, in *eks.DescribeAccessEntryInput, o ...func(*eks.Options)) (*eks.DescribeAccessEntryOutput, error) {
	return do(a.w, "eks:DescribeAccessEntry", in, func() (*eks.DescribeAccessEntryOutput, error) { return a.c.DescribeAccessEntry(ctx, in, o...) })
}

// ListAssociatedAccessPolicies makes the call and counts it
func (a awsEKS) ListAssociatedAccessPolicies(ctx context.Context, in *eks.ListAssociatedAccessPoliciesInput, o ...func(*eks.Options)) (*eks.ListAssociatedAccessPoliciesOutput, error) {
	return do(a.w, "eks:ListAssociatedAccessPolicies", in, func() (*eks.ListAssociatedAccessPoliciesOutput, error) {
		return a.c.ListAssociatedAccessPolicies(ctx, in, o...)
	})
}

// ListAddons makes the call and counts it
func (a awsEKS) ListAddons(ctx context.Context, in *eks.ListAddonsInput, o ...func(*eks.Options)) (*eks.ListAddonsOutput, error) {
	return do(a.w, "eks:ListAddons", in, func() (*eks.ListAddonsOutput, error) { return a.c.ListAddons(ctx, in, o...) })
}

// DescribeAddon makes the call and counts it
func (a awsEKS) DescribeAddon(ctx context.Context, in *eks.DescribeAddonInput, o ...func(*eks.Options)) (*eks.DescribeAddonOutput, error) {
	return do(a.w, "eks:DescribeAddon", in, func() (*eks.DescribeAddonOutput, error) { return a.c.DescribeAddon(ctx, in, o...) })
}

// awsIAM counts the IAM calls
type awsIAM struct {
	c awsinventory.IAM
	w wrap
}

// GetRole makes the call and counts it
func (a awsIAM) GetRole(ctx context.Context, in *iam.GetRoleInput, o ...func(*iam.Options)) (*iam.GetRoleOutput, error) {
	return do(a.w, "iam:GetRole", in, func() (*iam.GetRoleOutput, error) { return a.c.GetRole(ctx, in, o...) })
}

// ListAttachedRolePolicies makes the call and counts it
func (a awsIAM) ListAttachedRolePolicies(ctx context.Context, in *iam.ListAttachedRolePoliciesInput, o ...func(*iam.Options)) (*iam.ListAttachedRolePoliciesOutput, error) {
	return do(a.w, "iam:ListAttachedRolePolicies", in, func() (*iam.ListAttachedRolePoliciesOutput, error) {
		return a.c.ListAttachedRolePolicies(ctx, in, o...)
	})
}

// GetPolicy makes the call and counts it
func (a awsIAM) GetPolicy(ctx context.Context, in *iam.GetPolicyInput, o ...func(*iam.Options)) (*iam.GetPolicyOutput, error) {
	return do(a.w, "iam:GetPolicy", in, func() (*iam.GetPolicyOutput, error) { return a.c.GetPolicy(ctx, in, o...) })
}

// GetPolicyVersion makes the call and counts it
func (a awsIAM) GetPolicyVersion(ctx context.Context, in *iam.GetPolicyVersionInput, o ...func(*iam.Options)) (*iam.GetPolicyVersionOutput, error) {
	return do(a.w, "iam:GetPolicyVersion", in, func() (*iam.GetPolicyVersionOutput, error) { return a.c.GetPolicyVersion(ctx, in, o...) })
}

// ListRolePolicies makes the call and counts it
func (a awsIAM) ListRolePolicies(ctx context.Context, in *iam.ListRolePoliciesInput, o ...func(*iam.Options)) (*iam.ListRolePoliciesOutput, error) {
	return do(a.w, "iam:ListRolePolicies", in, func() (*iam.ListRolePoliciesOutput, error) { return a.c.ListRolePolicies(ctx, in, o...) })
}

// GetRolePolicy makes the call and counts it
func (a awsIAM) GetRolePolicy(ctx context.Context, in *iam.GetRolePolicyInput, o ...func(*iam.Options)) (*iam.GetRolePolicyOutput, error) {
	return do(a.w, "iam:GetRolePolicy", in, func() (*iam.GetRolePolicyOutput, error) { return a.c.GetRolePolicy(ctx, in, o...) })
}

// awsEC2 counts the EC2 calls
type awsEC2 struct {
	c awsinventory.EC2
	w wrap
}

// DescribeVolumes makes the call and counts it
func (a awsEC2) DescribeVolumes(ctx context.Context, in *ec2.DescribeVolumesInput, o ...func(*ec2.Options)) (*ec2.DescribeVolumesOutput, error) {
	return do(a.w, "ec2:DescribeVolumes", in, func() (*ec2.DescribeVolumesOutput, error) { return a.c.DescribeVolumes(ctx, in, o...) })
}

// DescribeSubnets makes the call and counts it
func (a awsEC2) DescribeSubnets(ctx context.Context, in *ec2.DescribeSubnetsInput, o ...func(*ec2.Options)) (*ec2.DescribeSubnetsOutput, error) {
	return do(a.w, "ec2:DescribeSubnets", in, func() (*ec2.DescribeSubnetsOutput, error) { return a.c.DescribeSubnets(ctx, in, o...) })
}

// DescribeVpcs makes the call and counts it
func (a awsEC2) DescribeVpcs(ctx context.Context, in *ec2.DescribeVpcsInput, o ...func(*ec2.Options)) (*ec2.DescribeVpcsOutput, error) {
	return do(a.w, "ec2:DescribeVpcs", in, func() (*ec2.DescribeVpcsOutput, error) { return a.c.DescribeVpcs(ctx, in, o...) })
}

// RecordARM takes ARM and a recorder, and gives back ARM that counts every read by its Azure RBAC action
func RecordARM(a azureinventory.ARM, r *Recorder) azureinventory.ARM { return CacheARM(a, r, nil) }

// CacheARM is RecordARM keeping each answer in cache too, as the fields Collect reads, so ReplayARM can apply the same read again
func CacheARM(a azureinventory.ARM, r *Recorder, cache *Cache) azureinventory.ARM {
	return recordedARM{a, wrap{r: r, cache: cache}}
}

// ReplayARM gives back ARM answering each read from cache, making none
func ReplayARM(cache *Cache) azureinventory.ARM {
	return recordedARM{nil, wrap{cache: cache, replay: true}}
}

// recordedARM counts the ARM reads
type recordedARM struct {
	a azureinventory.ARM
	w wrap
}

// Get reads the path and counts it under its action, invoking azureinventory.Permission, its defined in pkg/azureinventory/azureinventory.go
func (a recordedARM) Get(ctx context.Context, path string, out any) error {
	return a.w.json(azureinventory.Permission(path), path, out, func() error { return a.a.Get(ctx, path, out) })
}

// RecordGoogle takes the Google API and a recorder, and gives back an API that counts every call by its IAM permission
func RecordGoogle(a gcpinventory.API, r *Recorder) gcpinventory.API { return CacheGoogle(a, r, nil) }

// CacheGoogle is RecordGoogle keeping each answer in cache too, as the fields Collect reads, so ReplayGoogle can apply the same read again
func CacheGoogle(a gcpinventory.API, r *Recorder, cache *Cache) gcpinventory.API {
	return recordedGoogle{a, wrap{r: r, cache: cache}}
}

// ReplayGoogle gives back an API answering each call from cache, making none
func ReplayGoogle(cache *Cache) gcpinventory.API {
	return recordedGoogle{nil, wrap{cache: cache, replay: true}}
}

// recordedGoogle counts the Google calls
type recordedGoogle struct {
	a gcpinventory.API
	w wrap
}

// Get reads the URL and counts it under its permission, invoking gcpinventory.Permission, its defined in pkg/gcpinventory/gcpinventory.go
func (a recordedGoogle) Get(ctx context.Context, u string, out any) error {
	return a.w.json(gcpinventory.Permission(u), "GET "+u, out, func() error { return a.a.Get(ctx, u, out) })
}

// Post makes the call and counts it under its permission, the body is fixed for each URL Collect posts to, so the URL alone keys its answer
func (a recordedGoogle) Post(ctx context.Context, u string, body, out any) error {
	return a.w.json(gcpinventory.Permission(u), "POST "+u, out, func() error { return a.a.Post(ctx, u, body, out) })
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
