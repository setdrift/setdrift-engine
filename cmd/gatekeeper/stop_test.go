package main

import (
	"io"
	"net"
	"net/http"
	"testing"
	"time"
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
	case <-time.After(2 * time.Second):
		t.Fatal("no answer")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
