// tests the S3 destination against a local stand-in for an S3-compatible store, no cloud involved

package agent

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"setdrift.io/setdrift-engine/internal/uplink"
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
	key, _ := uplink.NewKey()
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

// check that over https to an S3-compatible endpoint the body goes as is, not in the aws-chunked form some stores reject
func TestS3PlainBodyOverTLS(t *testing.T) {
	var mu sync.Mutex
	var encodings []string
	var bodies [][]byte
	srv := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		encodings = append(encodings, r.Header.Get("Content-Encoding"))
		bodies = append(bodies, b)
		mu.Unlock()
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	// placeholder credentials for the stand-in, which checks none
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CA_BUNDLE", ca)
	d, err := NewS3(context.Background(), S3Options{Bucket: "acme-snapshots", Region: "us-east-1", Endpoint: srv.URL, PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	key, _ := uplink.NewKey()
	e := Entry{ID: "0193b6f0-0000-7000-8000-000000000002", Signature: snapshot.Sign(key, []byte("protobuf bytes")), Body: []byte("zstd bytes")}
	if out, err := d.Send(context.Background(), e); err != nil || out != Delivered {
		t.Fatalf("send: %v %v", out, err)
	}
	mu.Lock()
	defer mu.Unlock()
	for i, enc := range encodings {
		if strings.Contains(enc, "aws-chunked") {
			t.Fatalf("request %d used Content-Encoding %q", i, enc)
		}
	}
	if len(bodies) != 2 || string(bodies[1]) != "zstd bytes" {
		t.Fatalf("the store got %q", bodies)
	}
}

// check that with no region anywhere the destination fails at start rather than on every send
func TestS3NeedsRegion(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(t.TempDir(), "none"))
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	if _, err := NewS3(context.Background(), S3Options{Bucket: "acme-snapshots"}); err == nil || !strings.Contains(err.Error(), "--s3-region") {
		t.Fatalf("got %v, want an error naming --s3-region", err)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
