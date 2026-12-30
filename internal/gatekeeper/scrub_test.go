package gatekeeper

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"testing"
)

// check a made-up credential in a request's URL, its query or user info, never reaches the gatekeeper's log or health, only the method, the host and the class of what failed
func TestFailLogsNoURL(t *testing.T) {
	var logs bytes.Buffer
	g := &Gate{Log: slog.New(slog.NewTextHandler(&logs, nil))}
	err := fmt.Errorf("forwarding: %w", &url.Error{Op: "Post", URL: "https://made-up-gk-1" + "@" + "ingest.acme.test/v1?token=made-up-gk-2",
		Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("made-up-gk-3")}})
	g.fail("forward", err)
	if strings.Contains(logs.String(), "made-up-gk") || strings.Contains(g.lastErr, "made-up-gk") || !strings.Contains(logs.String(), "forwarding: Post ingest.acme.test: dial") {
		t.Errorf("logged %q, health %q", logs.String(), g.lastErr)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
