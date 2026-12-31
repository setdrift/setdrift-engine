package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/cryptotest"
	"time"

	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/pkg/agentconformance"
)

// check that stopping lets a snapshot already being forwarded finish, rather than cutting it between its seal and its answer
func TestStopFinishesWhatIsInFlight(t *testing.T) {
	started := make(chan struct{})
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		time.Sleep(200 * time.Millisecond)
		_, _ = io.WriteString(w, "done")
	})}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	got := make(chan string, 1)
	go func() {
		res, err := http.Get("http://" + l.Addr().String())
		if err != nil {
			got <- err.Error()
			return
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		got <- string(b)
	}()
	<-started
	stop(5*time.Second, srv)
	select {
	case b := <-got:
		if b != "done" {
			t.Fatalf("answer: %q", b)
		}
	// a long wait, the answer comes as soon as stop returns, a busy machine can hold it for seconds, and a passing test never waits it out
	case <-time.After(30 * time.Second):
		t.Fatal("no answer")
	}
}

// check that run listens and answers while ingest hasnt answered the first health report, which it sends at once rather than at the first tick
func TestListensBeforeIngestAnswers(t *testing.T) {
	cryptotest.SetGlobalRandom(t, 1)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	// enrolled already, as after a restart
	store := &uplink.FileStore{Path: filepath.Join(dir, "state.json")}
	st, err := store.Load(ctx, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if st.Key, err = uplink.NewKey(); err != nil {
		t.Fatal(err)
	}
	token := write("token", []byte("acme-token\n"))
	in := &uplink.Ingest{URL: fake.URL(), RootCAs: fake.RootCAs(), TokenFile: token, Store: store, Log: log,
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	if err := in.Prepare(ctx, st); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := key.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	jwks := `{"keys":[{"kty":"EC","crv":"P-256","kid":"acme","x":"` + enc(point[1:33]) + `","y":"` + enc(point[33:]) + `"}]}`
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	_ = l.Close()
	o := options{ingestURL: fake.URL(), ingestCA: write("ca.pem", fake.CAPEM), tokenFile: token, stateFile: store.Path, dir: filepath.Join(dir, "gate"),
		bufferDir: filepath.Join(dir, "buffer"), bufferMaxSize: "1Mi", bufferMaxAge: time.Hour, keysFile: write("jwks.json", []byte(jwks)),
		collector: "system:serviceaccount:setdrift:setdrift-agent", audience: "setdrift-gatekeeper", listen: listen, canary: "127.0.0.1:0", healthInterval: time.Hour}
	// the fake answers no health report while its locked
	fake.Mu.Lock()
	done := make(chan error, 1)
	go func() { done <- run(ctx, o, log) }()
	client := &http.Client{Timeout: time.Second}
	answered := false
	// long waits, a passing test never waits them out, a busy machine can hold the listener or the first report for seconds
	for end := time.Now().Add(30 * time.Second); !answered && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		res, err := client.Get("http://" + listen + "/statusz")
		if err == nil {
			_ = res.Body.Close()
			answered = res.StatusCode == http.StatusOK
		}
	}
	fake.Mu.Unlock()
	if !answered {
		t.Fatal("not listening while ingest hasnt answered")
	}
	reports := 0
	for end := time.Now().Add(30 * time.Second); reports == 0 && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		fake.Mu.Lock()
		reports = len(fake.Health)
		fake.Mu.Unlock()
	}
	if reports == 0 {
		t.Fatal("no health report at start")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
