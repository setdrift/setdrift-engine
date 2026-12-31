// tests the collector's gatekeeper destination: the NetworkPolicy check against listeners that stand in for the gatekeeper's two ports, and each answer's outcome

package agent

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/uplink"
)

// listen gives back the address of a TCP listener that accepts and closes, like an open port
func listen(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return l.Addr().String()
}

// closed gives back an address nothing listens on, like a port the policy blocks
func closed(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

// check the three outcomes of the policy check
func TestGateCheckPolicy(t *testing.T) {
	quick := func(g *Gate) *Gate {
		g.DialTimeout, g.Tries, g.TryEvery = 500*time.Millisecond, 3, time.Millisecond
		return g
	}
	ctx := context.Background()
	if err := quick(&Gate{Address: listen(t), Forbidden: []string{closed(t), closed(t)}}).CheckPolicy(ctx); err != nil {
		t.Fatalf("enforced: %v", err)
	}
	err := quick(&Gate{Address: listen(t), Forbidden: []string{closed(t), listen(t)}}).CheckPolicy(ctx)
	if !errors.Is(err, ErrPolicyNotEnforced) || !strings.Contains(err.Error(), "topology=single") {
		t.Fatalf("a forbidden address that connects: %v", err)
	}
	err = quick(&Gate{Address: closed(t), Forbidden: []string{listen(t)}}).CheckPolicy(ctx)
	if err == nil || errors.Is(err, ErrPolicyNotEnforced) {
		t.Fatalf("an unreachable gatekeeper proves nothing: %v", err)
	}
}

// check that a forbidden address that connects once and is then blocked counts as enforced, a network plugin can be a moment late
func TestGateCheckPolicyLateEnforcement(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		c, err := l.Accept()
		if err == nil {
			_ = c.Close()
		}
		_ = l.Close()
	}()
	g := &Gate{Address: listen(t), Forbidden: []string{l.Addr().String()}, DialTimeout: 500 * time.Millisecond, Tries: 5, TryEvery: 50 * time.Millisecond}
	if err := g.CheckPolicy(context.Background()); err != nil {
		t.Fatalf("%v", err)
	}
}

// check each answer of the gatekeeper, and that nothing is posted and Stop is called when the policy isnt enforced
func TestGateSend(t *testing.T) {
	code, posts := http.StatusOK, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		posts++
		if r.URL.Path != "/v1/snapshots" || r.Header.Get("X-SetDrift-Signature") != "" {
			t.Errorf("posted %s with signature %q", r.URL.Path, r.Header.Get("X-SetDrift-Signature"))
		}
		if got := r.Header.Get("Authorization"); got != "Bearer acme-collector-token" {
			t.Errorf("posted with Authorization %q", got)
		}
		w.Header().Set("X-SetDrift-Lockdown", "0a1b2c3d")
		w.WriteHeader(code)
	}))
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-collector-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := &Gate{Address: addr, Forbidden: []string{closed(t)}, DialTimeout: 500 * time.Millisecond, Tries: 2, TryEvery: time.Millisecond, TokenFile: tokenFile}
	e := Entry{ID: "0193f2a0-7b1c-7e5d-9a44-1c2d3e4f5a6b", Body: []byte("body")}
	for c, want := range map[int]Outcome{http.StatusOK: Delivered, http.StatusUnprocessableEntity: Drop, http.StatusLocked: Retry,
		http.StatusServiceUnavailable: Retry, http.StatusTooManyRequests: Retry, http.StatusFound: Retry, http.StatusUnauthorized: Retry} {
		code = c
		got, err := g.Send(context.Background(), e)
		if got != want || (c != http.StatusOK && err == nil) {
			t.Errorf("%d: outcome %v, error %v", c, got, err)
		}
		if c == http.StatusLocked && !strings.Contains(err.Error(), "0a1b2c3d") {
			t.Errorf("the lockdown id isn't in %q", err)
		}
		if c == http.StatusUnauthorized && !strings.Contains(err.Error(), "gatekeeper.serviceAccountKeys") {
			t.Errorf("a refused token doesn't say how to give the gatekeeper new keys: %q", err)
		}
	}
	// without its token the collector posts nothing
	posts = 0
	g.TokenFile = filepath.Join(t.TempDir(), "missing")
	if got, err := g.Send(context.Background(), e); got != Retry || err == nil || posts != 0 {
		t.Fatalf("without a token: outcome %v, error %v, posts %d", got, err, posts)
	}
	posts = 0
	var stopped error
	g = &Gate{Address: addr, Forbidden: []string{listen(t)}, DialTimeout: 500 * time.Millisecond, Tries: 2, TryEvery: time.Millisecond,
		Stop: func(err error) { stopped = err }}
	if got, err := g.Send(context.Background(), e); got != Retry || !errors.Is(err, ErrPolicyNotEnforced) || !errors.Is(stopped, ErrPolicyNotEnforced) {
		t.Fatalf("outcome %v, error %v, stopped %v", got, err, stopped)
	}
	if posts != 0 {
		t.Fatal("a snapshot was posted with the policy not enforced")
	}
}

// check that the collector waits at least as long as the gatekeeper's Retry-After says, on a 503 and on a 429
func TestGateSendRetryAfter(t *testing.T) {
	code := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(code)
	}))
	defer srv.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-collector-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g := &Gate{Address: strings.TrimPrefix(srv.URL, "http://"), Forbidden: []string{closed(t)}, DialTimeout: 500 * time.Millisecond, Tries: 2,
		TryEvery: time.Millisecond, TokenFile: tokenFile}
	for _, c := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		code = c
		got, err := g.Send(context.Background(), Entry{ID: "0193f2a0-7b1c-7e5d-9a44-1c2d3e4f5a6b", Body: []byte("body")})
		if got != Retry || err == nil {
			t.Fatalf("%d: outcome %v, error %v", c, got, err)
		}
		if w := uplink.Wait(err, minBackoff); w < 2*time.Minute {
			t.Errorf("%d: the collector waits %s, the gatekeeper asked for 2m", c, w)
		}
	}
}

// check the addresses come from the Service's environment and resolv.conf, and that a missing Service is an error that says what to do
func TestNewGate(t *testing.T) {
	env := map[string]string{"ACME_SETDRIFT_AGENT_GATEKEEPER_SERVICE_HOST": "10.96.12.7",
		"ACME_SETDRIFT_AGENT_GATEKEEPER_SERVICE_PORT_SUBMIT": "8080", "ACME_SETDRIFT_AGENT_GATEKEEPER_SERVICE_PORT_CANARY": "8081"}
	g, err := NewGate("acme-setdrift-agent-gatekeeper", func(k string) string { return env[k] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if g.Address != "10.96.12.7:8080" || g.Forbidden[0] != "10.96.12.7:8081" {
		t.Fatalf("%+v", g)
	}
	if _, err := NewGate("other", func(string) string { return "" }, nil); err == nil || !strings.Contains(err.Error(), "enableServiceLinks") {
		t.Fatalf("%v", err)
	}
	conf := filepath.Join(t.TempDir(), "resolv.conf")
	if err := os.WriteFile(conf, []byte("search shop.svc.cluster.local\nnameserver 10.96.0.10\nnameserver fd00::a\noptions ndots:5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := nameservers(conf); len(got) != 2 || got[0] != "10.96.0.10:53" || got[1] != "[fd00::a]:53" {
		t.Fatalf("%v", got)
	}
}

// check that a collector whose destination is the gatekeeper doesnt buffer or send a snapshot the gatekeeper's prescan would refuse, says why in its health, and buffers the next one that fits
func TestCollectorPrescans(t *testing.T) {
	a, _ := newTestAgent(t, &Gate{Address: closed(t)})
	ctx := context.Background()
	restore := contract.SetPrescanBudget(1)
	a.Snapshot(ctx, true)
	restore()
	if n, _, _ := a.Buffer.Stats(); n != 0 {
		t.Fatalf("%d snapshots buffered, want none", n)
	}
	h := a.Health()
	if !strings.Contains(h.LastError, contract.RuleCostly) || !strings.Contains(h.LastError, "MiB of reading") || h.DroppedSnapshots != 1 {
		t.Fatalf("health %+v", h)
	}
	a.Snapshot(ctx, true)
	if n, _, _ := a.Buffer.Stats(); n != 1 {
		t.Fatalf("%d snapshots buffered after it, want 1", n)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
