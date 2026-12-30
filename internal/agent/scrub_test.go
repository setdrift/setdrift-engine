package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fakediscovery "k8s.io/client-go/discovery/fake"
)

// check a made-up credential an API server's, a webhook's or the network's error quotes never reaches the agent's log or health, only its class and structure, with the agent's own words kept
func TestFailLogsNoErrorText(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	for _, c := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("listing secrets: %w", apierrors.NewInternalError(errors.New(`failed calling webhook "audit.acme.io": AccountKey=made-up-agent-1`))),
			"listing secrets: webhook failed (HTTP 500 InternalError; webhook audit.acme.io)"},
		{&url.Error{Op: "Post", URL: "https://ingest.acme.test/v1?token=made-up-agent-2", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("made-up-agent-3")}},
			"Post ingest.acme.test: dial"},
	} {
		logs.Reset()
		a.fail("snapshot", c.err)
		if strings.Contains(logs.String(), "made-up-agent") || !strings.Contains(logs.String(), c.want) || strings.Contains(a.lastErr, "made-up-agent") {
			t.Errorf("logged %q, health %q, want %q", logs.String(), a.lastErr, c.want)
		}
	}
}

// failingDiscovery is a discovery whose groups list fails with err
type failingDiscovery struct {
	*fakediscovery.FakeDiscovery
	err error
}

// ServerGroupsWithContext gives back the error
func (d failingDiscovery) ServerGroupsWithContext(context.Context) (*metav1.APIGroupList, error) {
	return nil, d.err
}

// check the self-check's warning on a discovery that failed logs its class and status alone, never a made-up credential the API server's error quotes
func TestSelfCheckLogsNoErrorText(t *testing.T) {
	f := newFakeAuthz(nil)
	check := f.check()
	check.Discovery = failingDiscovery{FakeDiscovery: fakeServed(), err: apierrors.NewServiceUnavailable(`token=made-up-check-1`)}
	var logs bytes.Buffer
	a := &Agent{Capturer: &Capturer{}, Store: &MemoryStore{}, Buffer: testBuffer(t), Dest: &healthDest{}, SelfCheck: check, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	if err := a.CheckPermissions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "made-up-check") || !strings.Contains(logs.String(), "unavailable (HTTP 503 ServiceUnavailable)") {
		t.Errorf("logged %q", logs.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
