// tests the S3 destination against a local stand-in for an S3-compatible store, no cloud involved

package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// check that a snapshot and its .sig land in the bucket under the prefix, the .sig first, and a server error asks for a retry
func TestS3Destination(t *testing.T) {
	var mu sync.Mutex
	var puts []string
	bodies := map[string][]byte{}
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		b, _ := io.ReadAll(r.Body)
		puts = append(puts, r.URL.Path)
		bodies[r.URL.Path] = b
	}))
	defer srv.Close()
	// placeholder credentials for the stand-in, which checks none
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	d, err := NewS3(context.Background(), S3Options{Bucket: "acme-snapshots", Prefix: "clusters/acme", Region: "us-east-1", Endpoint: srv.URL, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	key, _ := NewKey()
	body := []byte("protobuf bytes")
	e := Entry{ID: "0193b6f0-0000-7000-8000-000000000001", Signature: snapshot.Sign(key, body), Body: []byte("zstd bytes")}
	out, err := d.Send(context.Background(), e)
	if err != nil || out != Delivered {
		t.Fatalf("send: %v %v", out, err)
	}
	want := []string{"/acme-snapshots/clusters/acme/" + e.ID + ".pb.zst.sig", "/acme-snapshots/clusters/acme/" + e.ID + ".pb.zst"}
	if strings.Join(puts, ",") != strings.Join(want, ",") {
		t.Fatalf("puts %v, want %v", puts, want)
	}
	if string(bodies[want[1]]) != "zstd bytes" {
		t.Fatalf("body %q", bodies[want[1]])
	}
	sig, err := snapshot.ParseSig(bodies[want[0]])
	if err != nil || sig.Verify(body) != nil {
		t.Fatalf("the .sig in the bucket does not verify: %v", err)
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	if out, err := d.Send(context.Background(), e); out != Retry || err == nil {
		t.Fatalf("a 503 gave %v %v, want a retry", out, err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
