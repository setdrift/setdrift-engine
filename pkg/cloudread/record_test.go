// checks that each call is counted under its permission with the right outcome, on every cloud

package cloudread

import (
	"context"
	"errors"
	"os"
	"regexp"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/eks"
	"github.com/aws/smithy-go"

	"setdrift.io/setdrift-engine/pkg/awsinventory"
	"setdrift.io/setdrift-engine/pkg/azureinventory"
	"setdrift.io/setdrift-engine/pkg/gcpinventory"
)

// check that each cloud's errors get the outcome they mean
func TestClassify(t *testing.T) {
	for _, c := range []struct {
		name string
		err  error
		want Outcome
	}{
		{"answered", nil, Read},
		{"AWS access denied", &smithy.GenericAPIError{Code: "AccessDeniedException"}, Denied},
		{"EC2 unauthorized", &smithy.GenericAPIError{Code: "UnauthorizedOperation"}, Denied},
		{"AWS throttled", &smithy.GenericAPIError{Code: "ThrottlingException"}, Throttled},
		{"EC2 throttled", &smithy.GenericAPIError{Code: "RequestLimitExceeded"}, Throttled},
		{"IAM role gone", &smithy.GenericAPIError{Code: "NoSuchEntity"}, NotFound},
		{"EBS volume gone", &smithy.GenericAPIError{Code: "InvalidVolume.NotFound"}, NotFound},
		{"AWS other", &smithy.GenericAPIError{Code: "InternalFailure"}, Failed},
		{"ARM forbidden", &azureinventory.Error{Status: 403, Code: "AuthorizationFailed"}, Denied},
		{"ARM throttled", &azureinventory.Error{Status: 429}, Throttled},
		{"ARM not found", &azureinventory.Error{Status: 404}, NotFound},
		{"ARM unavailable", &azureinventory.Error{Status: 503}, Failed},
		{"Google forbidden", &gcpinventory.Error{Code: 403, Status: "PERMISSION_DENIED"}, Denied},
		{"Google throttled", &gcpinventory.Error{Code: 429, Status: "RESOURCE_EXHAUSTED"}, Throttled},
		{"out of time", context.DeadlineExceeded, Skipped},
		{"stopped", context.Canceled, Skipped},
		{"connection reset", errors.New("connection reset by peer"), Failed},
	} {
		if got := classify(c.err); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// check that one permission keeps one entry per outcome, sorted by permission then outcome, and that unmade calls are added as skipped
func TestRecorderCalls(t *testing.T) {
	var r Recorder
	for range 3 {
		r.Record("iam:GetRole", nil)
	}
	r.Record("iam:GetRole", &smithy.GenericAPIError{Code: "Throttling"})
	r.Record("eks:DescribeCluster", nil)
	r.SkipUnmade([]string{"eks:DescribeCluster", "ec2:DescribeVolumes"})
	want := []Call{{"ec2:DescribeVolumes", Skipped, 1}, {"eks:DescribeCluster", Read, 1}, {"iam:GetRole", Read, 3}, {"iam:GetRole", Throttled, 1}}
	if got := r.Calls(); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if !r.Has("iam:GetRole", Throttled) || r.Has("iam:GetRole", Denied) {
		t.Error("Has doesn't match the record")
	}
}

// fakeEKS answers DescribeCluster with err, and nothing else
type fakeEKS struct {
	awsinventory.EKS
	err error
}

// DescribeCluster gives back the fake's error
func (f fakeEKS) DescribeCluster(context.Context, *eks.DescribeClusterInput, ...func(*eks.Options)) (*eks.DescribeClusterOutput, error) {
	return &eks.DescribeClusterOutput{}, f.err
}

// check that a wrapped AWS client counts its call and passes the answer through
func TestRecordAWS(t *testing.T) {
	var r Recorder
	c := RecordAWS(awsinventory.Clients{EKS: fakeEKS{err: &smithy.GenericAPIError{Code: "AccessDeniedException"}}}, &r)
	if _, err := c.EKS.DescribeCluster(context.Background(), &eks.DescribeClusterInput{}); err == nil {
		t.Fatal("the error didn't pass through")
	}
	if got := r.Calls(); !slices.Equal(got, []Call{{"eks:DescribeCluster", Denied, 1}}) {
		t.Errorf("got %v", got)
	}
}

// check that every AWS wrapper method records the IAM action named after it, so a copy-paste slip can't count a call under another action
func TestRecordAWSActionNames(t *testing.T) {
	b, err := os.ReadFile("record.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`func \(a aws(EKS|IAM|EC2)\) (\w+)\([^\n]*\n\s*return do\(a\.w, "(\w+):(\w+)", in, func\(\) \(\*\w+\.(\w+)Output, error\) \{\s*return a\.c\.(\w+)\(`)
	var actions []string
	for _, m := range re.FindAllStringSubmatch(string(b), -1) {
		service := map[string]string{"EKS": "eks", "IAM": "iam", "EC2": "ec2"}[m[1]]
		if m[3] != service || m[4] != m[2] || m[5] != m[2] || m[6] != m[2] {
			t.Errorf("aws%s.%s records %s:%s", m[1], m[2], m[3], m[4])
		}
		actions = append(actions, m[3]+":"+m[4])
	}
	slices.Sort(actions)
	if !slices.Equal(actions, awsinventory.Reads()) {
		t.Errorf("the wrappers record %v, Reads is %v", actions, awsinventory.Reads())
	}
}

// fakeARM answers every read with err
type fakeARM struct{ err error }

// Get gives back the fake's error
func (f fakeARM) Get(context.Context, string, any) error { return f.err }

// fakeGoogle answers every call with err
type fakeGoogle struct{ err error }

// Get gives back the fake's error
func (f fakeGoogle) Get(context.Context, string, any) error { return f.err }

// Post gives back the fake's error
func (f fakeGoogle) Post(context.Context, string, any, any) error { return f.err }

// check that ARM and Google reads are counted under the permission their path needs
func TestRecordARMAndGoogle(t *testing.T) {
	var r Recorder
	_ = RecordARM(fakeARM{&azureinventory.Error{Status: 403}}, &r).Get(context.Background(),
		"/subscriptions/x/providers/Microsoft.ManagedIdentity/userAssignedIdentities?api-version=2023-01-31", nil)
	g := RecordGoogle(fakeGoogle{}, &r)
	_ = g.Get(context.Background(), "https://container.googleapis.com/v1/projects/acme/locations/us-central1/clusters/shop", nil)
	_ = g.Post(context.Background(), "https://cloudresourcemanager.googleapis.com/v1/projects/acme:getIamPolicy", nil, nil)
	want := []Call{{"Microsoft.ManagedIdentity/userAssignedIdentities/read", Denied, 1}, {"container.clusters.get", Read, 1},
		{"resourcemanager.projects.getIamPolicy", Read, 1}}
	if got := r.Calls(); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// check that the agent's value names name the chart's values, and export's the flags
func TestNames(t *testing.T) {
	_, err := GKE(Cluster{}, "", "", func() []string { return nil }, Values)
	if err == nil || err.Error() != "cloud needs more about this GKE cluster than the chart's values and the nodes show: set cloud.cluster, cloud.location and cloud.project" {
		t.Errorf("got %v", err)
	}
	_, err = GKE(Cluster{}, "", "", func() []string { return nil }, Flags)
	if err == nil || err.Error() != "--cloud needs more about this GKE cluster than the kubeconfig context and the nodes show: pass --cloud-cluster, --cloud-location and --cloud-project" {
		t.Errorf("got %v", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
