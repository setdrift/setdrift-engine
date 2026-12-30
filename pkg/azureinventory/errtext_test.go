package azureinventory

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"setdrift.io/setdrift-engine/pkg/redact"
)

// check an ARM error and a token failure print as their status and code alone, never the message ARM or Entra ID sent, each value made up
func TestErrorsPrintNoMessage(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"arm":    {&Error{Status: 403, Code: "AuthorizationFailed", Message: "token=made-up-a1"}, "listing: Azure returned HTTP 403 AuthorizationFailed"},
		"entra":  {&tokenError{err: &azidentity.AuthenticationFailedError{RawResponse: &http.Response{StatusCode: 401}}}, "listing: getting an Azure token: Entra ID returned HTTP 401"},
		"azcore": {&tokenError{err: &azcore.ResponseError{StatusCode: 400, ErrorCode: "invalid_client"}}, "listing: getting an Azure token: Azure returned HTTP 400 invalid_client"},
		"none":   {&tokenError{err: errors.New("token=made-up-a2")}, "listing: getting an Azure token: no credential could get one, sign in with az login or set the environment's credential"},
	} {
		got := redact.Scrub(fmt.Errorf("listing: %w", c.err))
		if got != c.want || strings.Contains(got, "made-up") {
			t.Errorf("%s: Scrub = %q, want %q", name, got, c.want)
		}
	}
}

// failingCred is a credential whose token request fails with a made-up value in its text
type failingCred struct{}

func (failingCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{}, errors.New("AADSTS7000215 client_secret=made-up-a3")
}

// check a credential that cant get a token makes ARM's Get fail with the token failure, which prints without the credential's text
func TestTokenFailurePrintsNoText(t *testing.T) {
	err := NewARM(failingCred{}).Get(context.Background(), "/subscriptions", &struct{}{})
	got := redact.Scrub(err)
	if want := "getting an Azure token: no credential could get one, sign in with az login or set the environment's credential"; got != want {
		t.Errorf("Scrub = %q, want %q", got, want)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
