// measures how long Secret values stay in memory during a capture of a real cluster, and the heap peak, with no new flag

package pipeline_test

import (
	"context"
	"net/http"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"
	"k8s.io/client-go/tools/clientcmd"

	"setdrift.io/setdrift-engine/internal/discover"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/pipeline"
	"setdrift.io/setdrift-engine/pkg/resource"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// secretPages records when each Secrets list page came back from the API server
type secretPages struct {
	mu    sync.Mutex
	times []time.Time
}

// pageTransport is one client's transport, noting its Secrets pages in a shared secretPages
type pageTransport struct {
	pages *secretPages
	next  http.RoundTripper
}

// RoundTrip passes the request on and notes the time a Secrets list answered
func (pt pageTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	s := pt.pages
	resp, err := pt.next.RoundTrip(r)
	// checking if its a list of core Secrets, all namespaces or one
	if err == nil && r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/secrets") {
		s.mu.Lock()
		s.times = append(s.times, time.Now())
		s.mu.Unlock()
	}
	return resp, err
}

// first gives back the time the first Secrets page came back
func (s *secretPages) first() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.times[0]
}

// timedStage runs a stage and notes when it finished
type timedStage struct {
	resource.Stage
	done time.Time
}

// Process runs the stage and records the time it ended
func (t *timedStage) Process(ctx context.Context, objs []*resource.Object) ([]*resource.Object, []*snapshotv1alpha1.Finding, error) {
	out, f, err := t.Stage.Process(ctx, objs)
	t.done = time.Now()
	return out, f, err
}

// redactTimes wraps a collector's redact func and notes, for each Secret, how long after its page arrived it was redacted
type redactTimes struct {
	mu       sync.Mutex
	pages    *secretPages
	n        int
	last     time.Time
	max, sum time.Duration
}

// wrap gives back inner with the timing added
// the n-th Secret came in page n / DefaultPageSize, since the Secrets are listed once across all namespaces
func (r *redactTimes) wrap(inner func(*resource.Object)) func(*resource.Object) {
	return func(o *resource.Object) {
		inner(o)
		// checking if its a core Secret, the other kinds arent timed
		if o.GetKind() != "Secret" {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.last = time.Now()
		r.pages.mu.Lock()
		hold := r.last.Sub(r.pages.times[r.n/collect.DefaultPageSize])
		r.pages.mu.Unlock()
		r.n++
		r.sum += hold
		r.max = max(r.max, hold)
	}
}

// check the time Secret values are held from the first Secrets page to redaction, and the heap peak, on the cluster SETDRIFT_REDACT_WINDOW names
// SETDRIFT_REDACT_OUT writes the snapshot there, to compare runs byte for byte
// SETDRIFT_REDACT_STAGE_ONLY leaves every value to the redact stage, as before the collector redacted each page
func TestRedactWindow(t *testing.T) {
	kctx := os.Getenv("SETDRIFT_REDACT_WINDOW")
	// checking if no kubeconfig context was given, if so the test is skipped, it needs a cluster
	if kctx == "" {
		t.Skip("set SETDRIFT_REDACT_WINDOW to a kubeconfig context")
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kctx}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.QPS, cfg.Burst = 50, 100
	pages := &secretPages{}
	cfg.WrapTransport = func(rt http.RoundTripper) http.RoundTripper { return pageTransport{pages: pages, next: rt} }
	dc, err := discover.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	md, err := metadata.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cc := &collect.ClusterCollector{Discovery: dc, Dynamic: dyn, Metadata: md}
	p := pipeline.New(cc)
	times := &redactTimes{pages: pages}
	// checking if the stage alone should redact, if so the collector's func is taken off, otherwise its timed
	if os.Getenv("SETDRIFT_REDACT_STAGE_ONLY") != "" {
		cc.Redact = nil
	} else {
		cc.Redact = times.wrap(cc.Redact)
	}
	red := &timedStage{Stage: p.Redactor}
	p.Redactor = red

	runtime.GC()
	pk := startPeak(t)
	start := time.Now()
	s, err := p.Run(context.Background(), snapshot.Meta{ID: "redact-window", CapturedAt: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	end := time.Now()
	first := pages.first()
	t.Logf("secret pages %d, resources %d", len(pages.times), len(s.GetResources()))
	t.Logf("capture %v, first Secrets page at +%v, redact stage done at +%v", end.Sub(start), first.Sub(start), red.done.Sub(start))
	// checking if the collector redacted, if so the window ends at the last Secret it redacted
	if times.n > 0 {
		t.Logf("per page: last Secret redacted at +%v, window %v", times.last.Sub(start), times.last.Sub(first))
		t.Logf("per page: %d Secrets, held from page arrival to redaction max %v, mean %v", times.n, times.max, times.sum/time.Duration(times.n))
	} else {
		var sum time.Duration
		// adding up each page's hold, from its arrival to the end of the redact stage
		for _, at := range pages.times {
			sum += red.done.Sub(at)
		}
		t.Logf("stage only: window %v, each page held until the stage ends, max %v, mean %v", red.done.Sub(first), red.done.Sub(first), sum/time.Duration(len(pages.times)))
	}
	t.Logf("peak heap in use %.0f MiB", mib(pk.Take()))
	// checking if the snapshot should be written, for a byte comparison
	if out := os.Getenv("SETDRIFT_REDACT_OUT"); out != "" {
		b, err := snapshot.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(out, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
