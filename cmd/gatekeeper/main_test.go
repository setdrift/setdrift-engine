// tests the readiness probe's status command and the flags run refuses

package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// check that status gives 0 for a forwarding gatekeeper and 1 for a locked or absent one
func TestStatus(t *testing.T) {
	code := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(code) }))
	defer srv.Close()
	listen := srv.URL[strings.LastIndex(srv.URL, ":"):]
	if got := status(listen); got != 0 {
		t.Fatalf("forwarding: %d", got)
	}
	code = http.StatusServiceUnavailable
	if got := status(listen); got != 1 {
		t.Fatalf("locked down: %d", got)
	}
	srv.Close()
	if got := status(listen); got != 1 {
		t.Fatalf("not answering: %d", got)
	}
}

// check that run refuses an ingest URL thats not a plain https base URL
func TestRunRefusesIngestURL(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, u := range []string{"", "http://ingest.example.com", "https://acme:pw@ingest.example.com", "https://ingest.example.com/?a=b"} {
		if err := run(context.Background(), options{ingestURL: u}, log); err == nil || !strings.Contains(err.Error(), "--ingest-url") {
			t.Errorf("%q: %v", u, err)
		}
	}
}

// check that sizes read like the chart writes them, and anything else is refused
func TestByteSize(t *testing.T) {
	for in, want := range map[string]int64{"200Mi": 200 << 20, "1Gi": 1 << 30, "1.5Gi": 3 << 29, "500M": 500e6, "64Ki": 64 << 10, "4096": 4096} {
		if got, err := byteSize(in); err != nil || got != want {
			t.Errorf("%q: %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "Mi", "-1Mi", "0", "1e3", "10m", "ten", "9999999999Ti"} {
		if got, err := byteSize(in); err == nil {
			t.Errorf("%q: read as %d", in, got)
		}
	}
}

// check that the gatekeeper binary links none of the collector: only the packages listed here, no Kubernetes library, and no module beyond the ones named
// a new import fails this until its added here, so what the customer's pinned digest holds changes on purpose and never by way of the agent
func TestLinksNothingOfTheCollector(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const engine = "setdrift.io/setdrift-engine/"
	ours := []string{"cmd/gatekeeper", "internal/errclass", "internal/gatekeeper", "internal/gatekeeper/contract", "internal/memlimit", "internal/uplink", "internal/version", "internal/workcount",
		"pkg/agentprotocol", "pkg/snapshot/seal", "pkg/snapshot/v1alpha1"}
	modules := []string{"github.com/klauspost/compress", "github.com/spf13/pflag", "google.golang.org/protobuf"}
	deps := strings.Fields(string(out))
	if len(deps) < len(ours) {
		t.Fatalf("go list gave %d packages", len(deps))
	}
	for _, dep := range deps {
		if rest, ok := strings.CutPrefix(dep, engine); ok {
			if !slices.Contains(ours, rest) {
				t.Errorf("the gatekeeper links %s, which isn't one of its packages", dep)
			}
			continue
		}
		if !slices.ContainsFunc(modules, func(m string) bool { return dep == m || strings.HasPrefix(dep, m+"/") }) {
			t.Errorf("the gatekeeper links %s, a module it didn't link before", dep)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
