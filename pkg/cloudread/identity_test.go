// checks that the cloud read signs in through the pod's workload identity alone and refuses the node's identity on every cloud

package cloudread

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// env gives back an Env reading the map given
func env(m map[string]string) Env { return func(k string) string { return m[k] } }

// check that AWS signs in only through Pod Identity or IRSA, never IMDS or static keys
func TestAWSConfig(t *testing.T) {
	for _, c := range []struct {
		name string
		env  map[string]string
		path string
		err  string
	}{
		{"Pod Identity", map[string]string{"AWS_CONTAINER_CREDENTIALS_FULL_URI": "http://169.254.170.23/v1/credentials",
			"AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE": "/var/run/secrets/pods.eks.amazonaws.com/serviceaccount/eks-pod-identity-token"}, "pod-identity", ""},
		{"IRSA", map[string]string{"AWS_WEB_IDENTITY_TOKEN_FILE": "/var/run/secrets/eks.amazonaws.com/serviceaccount/token",
			"AWS_ROLE_ARN": "arn:aws:iam::111122223333:role/sd-aws-cloudread-shop-role"}, "irsa", ""},
		{"nothing, so not the node's role", nil, "", "the node's role is never used"},
		{"static keys", map[string]string{"AWS_ACCESS_KEY_ID": "x", "AWS_WEB_IDENTITY_TOKEN_FILE": "/t", "AWS_ROLE_ARN": "arn"}, "", "static AWS keys"},
	} {
		t.Setenv("AWS_EC2_METADATA_DISABLED", "")
		cfg, path, err := AWSConfig(context.Background(), "us-east-2", env(c.env))
		if c.err != "" {
			if !IsNoIdentity(err) || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: got %v, want %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || path != c.path || cfg.Region != "us-east-2" {
			t.Errorf("%s: got %q, %v", c.name, path, err)
		}
	}
}

// check that Azure signs in only with what the workload identity webhook injects
func TestAzureCredential(t *testing.T) {
	if _, err := AzureCredential(env(nil)); !IsNoIdentity(err) || !strings.Contains(err.Error(), "AZURE_CLIENT_ID, AZURE_TENANT_ID, AZURE_FEDERATED_TOKEN_FILE") {
		t.Errorf("no webhook env: %v", err)
	}
	cred, err := AzureCredential(env(map[string]string{"AZURE_CLIENT_ID": "00000000-0000-0000-0000-000000000000",
		"AZURE_TENANT_ID": "11111111-1111-1111-1111-111111111111", "AZURE_FEDERATED_TOKEN_FILE": "/var/run/secrets/azure/tokens/azure-identity-token"}))
	if err != nil || cred == nil {
		t.Errorf("webhook env: %v", err)
	}
}

// check that the GKE tokens are taken only when the metadata server answers as the pool or the named account, never as the node
func TestGoogleTokens(t *testing.T) {
	for _, c := range []struct {
		name, email, account string
		err                  error
		want                 string
	}{
		{name: "direct principal grant", email: "example-project.svc.id.goog\n"},
		{name: "named account", email: "orders@example-project.iam.gserviceaccount.com", account: "orders@example-project.iam.gserviceaccount.com"},
		{name: "the node's account", email: "node@example.com", want: "the node's service account is never used"},
		{name: "another account than named", email: "x@example-project.iam.gserviceaccount.com", account: "orders@example-project.iam.gserviceaccount.com", want: "node's identity"},
		{name: "no metadata server", err: errors.New("dial tcp 169.254.169.254:80: i/o timeout"), want: "didn't answer"},
	} {
		md := func(context.Context, string) (string, error) { return c.email, c.err }
		ts, who, err := GoogleTokens(context.Background(), "example-project", c.account, md)
		if c.want != "" {
			if !IsNoIdentity(err) || !strings.Contains(err.Error(), c.want) || ts != nil {
				t.Errorf("%s: got %v, want %q", c.name, err, c.want)
			}
			continue
		}
		if err != nil || ts == nil || who != strings.TrimSpace(c.email) {
			t.Errorf("%s: got %q, %v", c.name, who, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
