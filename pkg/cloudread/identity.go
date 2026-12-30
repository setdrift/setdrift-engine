// signs in to the cloud through the pod's workload identity alone, EKS Pod Identity or IRSA, Entra Workload ID, or GKE Workload Identity Federation
// it never falls back to the node's identity, which is often broad: no IMDS on AWS, no DefaultAzureCredential on Azure, and the GKE token's identity is checked
// nobody types a key, a secret or a token, the cloud's own webhook or metadata server gives each one to the pod

package cloudread

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"cloud.google.com/go/compute/metadata"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// NoIdentityError is a cloud read that has no workload identity to sign in with, or would sign in as the node, which is refused
type NoIdentityError struct {
	// what is missing or was refused, and how to fix it, a sentence with no credential in it
	Reason string
}

// Error gives back the reason
func (e *NoIdentityError) Error() string { return "no workload identity: " + e.Reason }

// Env reads an environment variable, os.Getenv outside tests
type Env func(string) string

// AWSConfig takes the region and the environment, and gives back an AWS config that signs in through Pod Identity or IRSA only
// IMDS is turned off, so the node's instance role is never used, and the shared config files are skipped, so no profile on the image can be either
// static keys in the environment are refused, the agent signs in through its ServiceAccount alone
func AWSConfig(ctx context.Context, region string, env Env) (aws.Config, string, error) {
	path := ""
	// checking which workload identity the pod was given, Pod Identity's agent sets the container credentials, IRSA's webhook the token file and role
	switch {
	case env("AWS_ACCESS_KEY_ID") != "" || env("AWS_SECRET_ACCESS_KEY") != "":
		return aws.Config{}, "", &NoIdentityError{Reason: "the pod has static AWS keys in its environment; the agent signs in through EKS Pod Identity or IRSA only, so remove them"}
	case env("AWS_CONTAINER_CREDENTIALS_FULL_URI") != "" && env("AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE") != "":
		path = "pod-identity"
	case env("AWS_WEB_IDENTITY_TOKEN_FILE") != "" && env("AWS_ROLE_ARN") != "":
		path = "irsa"
	default:
		return aws.Config{}, "", &NoIdentityError{Reason: "the pod got no EKS Pod Identity or IRSA credentials; create the Pod Identity association for its ServiceAccount " +
			"(or set cloud.aws.roleArn for IRSA), then restart the agent; the node's role is never used"}
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region),
		awsconfig.WithEC2IMDSClientEnableState(imds.ClientDisabled),
		awsconfig.WithSharedConfigFiles([]string{}), awsconfig.WithSharedCredentialsFiles([]string{}),
		// the SDK's standard retryer backs off on throttling, a few tries at most so the read stays inside its deadline
		awsconfig.WithRetryMaxAttempts(3))
	if err != nil {
		return aws.Config{}, "", fmt.Errorf("loading the AWS workload identity: %w", err)
	}
	return cfg, path, nil
}

// AzureCredential takes the environment and gives back a credential for Entra Workload ID alone, from what the workload identity webhook injects
// it never uses DefaultAzureCredential, which would fall back to the node's managed identity
func AzureCredential(env Env) (azcore.TokenCredential, error) {
	var missing []string
	// going through what the webhook injects when the pod has the azure.workload.identity/use label and its ServiceAccount a client id
	for _, v := range []string{"AZURE_CLIENT_ID", "AZURE_TENANT_ID", "AZURE_FEDERATED_TOKEN_FILE"} {
		if env(v) == "" {
			missing = append(missing, v)
		}
	}
	if len(missing) > 0 {
		return nil, &NoIdentityError{Reason: "the pod got no Entra Workload ID (" + strings.Join(missing, ", ") + " not set); set cloud.azure.clientId, " +
			"check the cluster has workload identity on, then restart the agent; the node's managed identity is never used"}
	}
	cred, err := azidentity.NewWorkloadIdentityCredential(&azidentity.WorkloadIdentityCredentialOptions{
		ClientID: env("AZURE_CLIENT_ID"), TenantID: env("AZURE_TENANT_ID"), TokenFilePath: env("AZURE_FEDERATED_TOKEN_FILE")})
	if err != nil {
		return nil, fmt.Errorf("loading the Entra workload identity: %w", err)
	}
	return cred, nil
}

// Metadata reads one value from the GKE metadata server, a test passes a fake
type Metadata func(ctx context.Context, suffix string) (string, error)

// GKEMetadata gives back a Metadata reading the GKE metadata server, with a short timeout so a blocked server fails fast
func GKEMetadata() Metadata {
	c := metadata.NewClient(&http.Client{Timeout: 5 * time.Second})
	return c.GetWithContext
}

// GoogleTokens takes the project, the Google service account the agent's ServiceAccount names, empty for a direct principal grant, and the metadata server
// it gives back tokens from the GKE metadata server, after checking whom they are for
// with Workload Identity on the node pool, the server answers as the pool, <project>.svc.id.goog, or as the named Google service account
// any other answer is the node's own service account, which is refused
func GoogleTokens(ctx context.Context, project, account string, md Metadata) (oauth2.TokenSource, string, error) {
	email, err := md(ctx, "instance/service-accounts/default/email")
	if err != nil {
		return nil, "", &NoIdentityError{Reason: "the GKE metadata server didn't answer on 169.254.169.254 or 169.254.169.252:988 (" + err.Error() +
			"); check Workload Identity is on for the node pool and the NetworkPolicy allows it"}
	}
	email = strings.TrimSpace(email)
	pool := project + ".svc.id.goog"
	// checking whom the tokens would be for, the pool or the account the agent's ServiceAccount names
	if !strings.EqualFold(email, pool) && (account == "" || !strings.EqualFold(email, account)) {
		return nil, "", &NoIdentityError{Reason: "the GKE metadata server answers as " + email + ", which is the node's identity, not the workload pool " + pool +
			"; turn on Workload Identity (GKE_METADATA) for the node pool; the node's service account is never used"}
	}
	return google.ComputeTokenSource("", "https://www.googleapis.com/auth/cloud-platform"), email, nil
}

// signIn takes the cloud, what to check when the cloud refuses the pod's token, and the call that signs in, and makes it
// a refusal is a NoIdentityError naming what to check; a timeout or a network error is given back as it is, so the read counts the cloud as out of reach
func signIn(ctx context.Context, cloud, fix string, fetch func(context.Context) error) error {
	err := fetch(ctx)
	if err == nil {
		return nil
	}
	var netErr net.Error
	if ctx.Err() != nil || errors.As(err, &netErr) || classify(err) == Skipped {
		return fmt.Errorf("signing in to %s: %w", cloud, err)
	}
	return &NoIdentityError{Reason: cloud + " refused the pod's workload identity token (" + errorText(err) + "); check " + fix}
}

// IsNoIdentity tells if err says there was no workload identity to sign in with
func IsNoIdentity(err error) bool {
	var e *NoIdentityError
	return errors.As(err, &e)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
