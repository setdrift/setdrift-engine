// checks a request that fails once its context has ended is told as ended, whatever the transport or the body reader said

package uplink

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// broken is a body that fails to read
type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (broken) Close() error             { return nil }

// check that a failed request and a failed body read, once the deadline passed, are the deadline and not the transport's or the decoder's error
func TestEndedContextIsTheReason(t *testing.T) {
	for name, answer := range map[string]rtFunc{
		"the request fails": func(*http.Request) (*http.Response, error) { return nil, errors.New("broken") },
		"the body fails": func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: broken{}}, nil
		},
	} {
		c := &http.Client{Transport: answer}
		in := &Ingest{URL: "https://ingest.acme.test", Now: time.Now}
		var reply agentprotocol.HealthReply
		_, _, err := in.post(passed{context.Background()}, c, agentprotocol.PathHealth, struct{}{}, &reply)
		if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
			t.Errorf("post, %s: got %v, want the deadline", name, err)
		}
	}
	in := &Ingest{URL: "https://ingest.acme.test", Now: time.Now, cert: &tls.Certificate{}}
	in.mutual = &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("broken") })}
	if _, err := in.Send(passed{context.Background()}, Entry{ID: "s1"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("send: got %v, want the deadline", err)
	}
}

// check that a body that fails to read while the context still runs is that failure
func TestBodyFailureIsTheReason(t *testing.T) {
	c := &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: broken{}}, nil
	})}
	var reply agentprotocol.HealthReply
	_, _, err := (&Ingest{URL: "https://ingest.acme.test", Now: time.Now}).post(context.Background(), c, agentprotocol.PathHealth, struct{}{}, &reply)
	var read *readError
	if !errors.As(err, &read) || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("got %v, want the read failure", err)
	}
}

// check that an enrollment whose answer's ids aren't plain ids, or hold the token, is never taken, so they're never logged
func TestEnrollRefusesOddIDs(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour)},
		&x509.Certificate{SerialNumber: big.NewInt(1)}, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	cert := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	for _, c := range []struct {
		cluster, org string
		taken        bool
	}{
		{"c1", "o1", true},
		{"0190b4a2-1111-7000-8000-000000000001", "", true},
		{"c 1", "o1", false},
		{"c1", "o\n1", false},
		{strings.Repeat("c", 65), "o1", false},
		{"c-acme-token", "o1", false},
		{"c1", "acme-token", false},
	} {
		body, err := json.Marshal(agentprotocol.Enrolled{ClusterID: c.cluster, OrgID: c.org, Certificate: cert})
		if err != nil {
			t.Fatal(err)
		}
		var log strings.Builder
		in := &Ingest{URL: "https://ingest.acme.test", TokenFile: tokenFile, Store: &MemoryStore{}, Now: time.Now,
			Log: slog.New(slog.NewTextHandler(&log, nil)), Fingerprint: func(context.Context) (string, error) { return "uid", nil }}
		in.plain = &http.Client{Transport: rtFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, nil
		})}
		err = in.enroll(context.Background(), &State{Key: key})
		if c.taken != (err == nil) || !c.taken && !errors.Is(err, ErrSpentToken) || !c.taken && log.Len() > 0 {
			t.Errorf("cluster %q org %q: %v", c.cluster, c.org, err)
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
