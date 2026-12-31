// handles the HTTP side of reading Google Cloud, requests signed with a token from Google's sign-in library, and the manifest helper Collect uses

package gcpinventory

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"setdrift.io/setdrift-engine/internal/retry"
	"setdrift.io/setdrift-engine/pkg/redact"
)

// hosts are the Google APIs Collect reads, a URL anywhere else is refused so the token never goes elsewhere
var hosts = map[string]bool{
	"container.googleapis.com":            true,
	"iam.googleapis.com":                  true,
	"cloudresourcemanager.googleapis.com": true,
}

// Error is an error a Google API gave back, with its HTTP status and Google's status and message
type Error struct {
	// the HTTP status code
	Code int
	// Google's status, like PERMISSION_DENIED, and its message
	Status, Message string
}

// Error gives back the error as one line
func (e *Error) Error() string {
	return fmt.Sprintf("Google Cloud returned %d %s: %s", e.Code, e.Status, e.Message)
}

// DescribeError gives the error as its HTTP status and Google's status, never Google's message, like Google Cloud returned HTTP 403 PERMISSION_DENIED
// redact.ErrorText and redact.Scrub ask it first, the status says what to fix
func (e *Error) DescribeError() string {
	// invoking redact.CloudText, its defined in pkg/redact/cloudtext.go
	return redact.CloudText("Google Cloud", e.Code, e.Status)
}

// httpAPI reads Google's APIs over HTTP with a bearer token from ts
type httpAPI struct {
	// where each request's bearer token comes from
	ts oauth2.TokenSource
	// the HTTP client, with a 60 second timeout
	client *http.Client
}

// NewAPI gives back Google's APIs over HTTP, signed with tokens from ts
func NewAPI(ts oauth2.TokenSource) API {
	return &httpAPI{ts: ts, client: &http.Client{Timeout: 60 * time.Second}}
}

// DefaultTokens gives back tokens from Google's application default credentials, read-only use of the cloud-platform scope
// thats gcloud auth application-default login, GOOGLE_APPLICATION_CREDENTIALS, or the metadata server on Google Cloud
func DefaultTokens(ctx context.Context) (oauth2.TokenSource, error) {
	return google.DefaultTokenSource(ctx, "https://www.googleapis.com/auth/cloud-platform")
}

// Get takes a URL and reads its JSON answer into out
func (a *httpAPI) Get(ctx context.Context, u string, out any) error {
	return a.do(ctx, http.MethodGet, u, nil, out)
}

// Post sends body to u and reads the answer into out, Google's getIamPolicy reads are POSTs
func (a *httpAPI) Post(ctx context.Context, u string, body, out any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return a.do(ctx, http.MethodPost, u, b, out)
}

// do takes a method, a URL and an optional JSON body, makes one request and decodes the answer into out
// it checks the host first so the token only goes to the APIs Collect reads
func (a *httpAPI) do(ctx context.Context, method, u string, body []byte, out any) error {
	pu, err := url.Parse(u)
	// checking if the URL doesnt parse or isnt one of the APIs Collect reads over https, if so its refused, so the token never goes elsewhere
	if err != nil || pu.Scheme != "https" || !hosts[pu.Host] {
		return fmt.Errorf("refusing to send a Google token to %s, which isn't an API setdrift reads", u)
	}
	// asking the token source for a token, refreshed when its expired
	tok, err := a.ts.Token()
	if err != nil {
		return err
	}
	// sending the request, again after a 429 or 503 as long as Google's Retry-After asks, invoking retry.Do, its defined in internal/retry/retry.go
	resp, err := retry.Do(ctx, func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		tok.SetAuthHeader(req)
		req.Header.Set("Accept", "application/json")
		// checking if theres a body, if so its JSON
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return a.client.Do(req)
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	// reading at most 32 MiB, more than any of these reads gives
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return err
	}
	// checking if Google refused, if so its status and message become the error
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error struct {
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"error"`
		}
		// the error is ignored since a body that isnt Google's error shape still gives the HTTP status
		_ = json.Unmarshal(b, &e)
		return &Error{Code: resp.StatusCode, Status: e.Error.Status, Message: e.Error.Message}
	}
	return json.Unmarshal(b, out)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
