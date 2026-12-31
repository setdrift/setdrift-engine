// checks that ARM over HTTP sends a throttled read again, as long as ARM's Retry-After asks, and a refused one only once

package azureinventory

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
)

// staticCred gives back one fixed token, for tests
type staticCred struct{}

// GetToken gives back a fixed token
func (staticCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "x"}, nil
}

// roundTrip answers each request in turn from the statuses given, and counts them
type roundTrip struct {
	statuses []int
	n        int
}

// RoundTrip answers with the next status
func (r *roundTrip) RoundTrip(*http.Request) (*http.Response, error) {
	s := r.statuses[r.n]
	r.n++
	return &http.Response{StatusCode: s, Header: http.Header{"Retry-After": {"0"}}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
}

// check the tries for a throttled, briefly down and refused read
func TestRetryThrottled(t *testing.T) {
	for _, c := range []struct {
		statuses []int
		tries    int
		ok       bool
	}{{[]int{429, 200}, 2, true}, {[]int{503, 429, 200}, 3, true}, {[]int{429, 429, 429, 200}, 3, false}, {[]int{403, 200}, 1, false}} {
		rt := &roundTrip{statuses: c.statuses}
		arm := &httpARM{cred: staticCred{}, client: &http.Client{Transport: rt}}
		err := arm.Get(context.Background(), "/subscriptions/x/providers/Microsoft.ContainerService/managedClusters?api-version=2024-09-01", &struct{}{})
		if rt.n != c.tries || (err == nil) != c.ok {
			t.Errorf("%v: %d tries, %v", c.statuses, rt.n, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
