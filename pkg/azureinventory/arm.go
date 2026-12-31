// handles the HTTP side of reading Azure Resource Manager, GETs signed with a token from the Azure sign-in library, and the manifest helper Collect uses

package azureinventory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"

	"setdrift.io/setdrift-engine/internal/retry"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// endpoint is Azure Resource Manager in Azure's public cloud, the sovereign clouds arent supported yet
const endpoint = "https://management.azure.com"

// Error is an error ARM gave back, with its HTTP status and ARM's code and message
type Error struct {
	// the HTTP status, like 403
	Status int
	// ARM's error code, like AuthorizationFailed, and its message
	Code, Message string
}

// Error gives back the error as one line
func (e *Error) Error() string {
	return fmt.Sprintf("Azure returned %d %s: %s", e.Status, e.Code, e.Message)
}

// DescribeError gives the error as its HTTP status and ARM's code, never ARM's message, like Azure returned HTTP 403 AuthorizationFailed
// redact.ErrorText and redact.Scrub ask it first, the code says what to fix
func (e *Error) DescribeError() string {
	// invoking redact.CloudText, its defined in pkg/redact/cloudtext.go
	return redact.CloudText("Azure", e.Status, e.Code)
}

// tokenError is a credential's failure to get a token for ARM, its text is the credential's, which can quote what Entra ID sent
type tokenError struct{ err error }

func (e *tokenError) Error() string { return "getting an Azure token: " + e.err.Error() }
func (e *tokenError) Unwrap() error { return e.err }

// DescribeError gives the failure as Entra ID's HTTP status when it answered, or says no credential could get one, never the credential's text
func (e *tokenError) DescribeError() string {
	var af *azidentity.AuthenticationFailedError
	// checking if Entra ID answered, if so its status is kept
	if errors.As(e.err, &af) && af.RawResponse != nil {
		return "getting an Azure token: " + redact.CloudText("Entra ID", af.RawResponse.StatusCode, "")
	}
	var re *azcore.ResponseError
	if errors.As(e.err, &re) {
		return "getting an Azure token: " + redact.CloudText("Azure", re.StatusCode, re.ErrorCode)
	}
	return "getting an Azure token: no credential could get one, sign in with az login or set the environment's credential"
}

// httpARM reads ARM over HTTP with a bearer token from cred
type httpARM struct {
	// gives the bearer token each request is signed with
	cred azcore.TokenCredential
	// sends the requests, with a timeout so a hung read doesnt stall the export
	client *http.Client
}

// NewARM takes a token credential, like azidentity's DefaultAzureCredential, and gives back ARM over HTTP with each request signed by it
// each request times out after 60 seconds
func NewARM(cred azcore.TokenCredential) ARM {
	return &httpARM{cred: cred, client: &http.Client{Timeout: 60 * time.Second}}
}

// Get takes a path and reads it from ARM into out
// a path starting with / is under the endpoint, anything else is a full nextLink URL that must be on it
func (a *httpARM) Get(ctx context.Context, path string, out any) error {
	u := path
	// checking if its a path, if so its put under the endpoint
	if strings.HasPrefix(path, "/") {
		u = endpoint + path
	}
	// checking if the URL isnt ARM's, if so its refused, so the token never goes to a nextLink pointing elsewhere
	if !strings.HasPrefix(u, endpoint+"/") {
		return fmt.Errorf("refusing to send an Azure token to %s, which isn't Azure Resource Manager", u)
	}
	// getting a token for ARM from the credential
	tok, err := a.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{endpoint + "/.default"}})
	if err != nil {
		return &tokenError{err: err}
	}
	// sending the request, again after a 429 or 503 as long as ARM's Retry-After asks, invoking retry.Do, its defined in internal/retry/retry.go
	resp, err := retry.Do(ctx, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		// signing the request with the token and asking for JSON
		req.Header.Set("Authorization", "Bearer "+tok.Token)
		req.Header.Set("Accept", "application/json")
		return a.client.Do(req)
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// reading at most 32 MiB, more than any of these reads gives
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	// checking if ARM refused, if so its code and message become the error
	if resp.StatusCode != http.StatusOK {
		// the error body ARM sends, its code and message
		var e struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		// the error is ignored since a body that doesnt parse still leaves the status to report
		_ = json.Unmarshal(body, &e)
		return &Error{Status: resp.StatusCode, Code: e.Error.Code, Message: e.Error.Message}
	}
	// reading the answer into out
	return json.Unmarshal(body, out)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
