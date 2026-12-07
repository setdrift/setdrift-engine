// handles the HTTP side of reading Azure Resource Manager, GETs signed with a token from the Azure sign-in library, and the manifest helper Collect uses

package azureinventory

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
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
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	// signing the request with the token and asking for JSON
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	req.Header.Set("Accept", "application/json")
	// sending the request
	resp, err := a.client.Do(req)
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

// annotation takes a snapshot's manifest JSON and a key, and gives back that annotation, empty when the manifest has none
func annotation(manifest, key string) string {
	// the one part of the manifest annotation reads
	var m struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	// the error is ignored since its a snapshot's manifest, JSON the export wrote
	_ = json.Unmarshal([]byte(manifest), &m)
	return m.Metadata.Annotations[key]
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
