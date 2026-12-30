// errors from a destination that quote a credential the server sent are never logged

package agent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
)

// fakeAWSKey is shaped like an AWS access key id, put together here so no file holds it whole
var fakeAWSKey = "AK" + "IA" + strings.Repeat("Q", 16)

// malformedHeader gives back the URL of a server whose answer has line as a header line, which isnt one, so the client's error quotes it
func malformedHeader(t *testing.T, line string) string {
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
			_, _ = http.ReadRequest(bufio.NewReader(c))
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\n" + line + "\r\nContent-Length: 0\r\n\r\n"))
			_ = c.Close()
		}
	}()
	return "http://" + l.Addr().String()
}

// headerDest is a destination whose health reports and snapshot requests reach a server with a malformed header line
type headerDest struct {
	fakeDest
	url string
}

func (d *headerDest) get(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.url, nil)
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = res.Body.Close()
	}
	return err
}

func (d *headerDest) ReportHealth(ctx context.Context, _ Health) (HealthReply, error) {
	return HealthReply{}, d.get(ctx)
}

func (d *headerDest) SnapshotRequested(ctx context.Context) (bool, error) {
	return false, d.get(ctx)
}

// check that a health report or snapshot request whose answer quotes a credential in a malformed header line never logs it
func TestHeaderCredentialNotLogged(t *testing.T) {
	dest := &headerDest{fakeDest: fakeDest{outcome: Delivered}, url: malformedHeader(t, "key "+fakeAWSKey)}
	if err := dest.get(context.Background()); err == nil || !strings.Contains(err.Error(), fakeAWSKey) {
		t.Fatalf("the client's error doesn't quote the header line, the test proves nothing: %v", err)
	}
	a, _ := newTestAgent(t, dest)
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	a.reportHealth(context.Background())
	if err := a.askGatekeeper(context.Background()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), fakeAWSKey) {
		t.Fatalf("the credential was logged:\n%s", logs.String())
	}
	if n := strings.Count(logs.String(), "transport connection broken: error (textproto.ProtocolError)"); n != 2 {
		t.Fatalf("want both warnings with the header line cut, got %d:\n%s", n, logs.String())
	}
}

// check that a credential in an error with no server quote is still left out, by redact.Message on the words Scrub keeps, or the detector after
func TestErrorTextDetector(t *testing.T) {
	if got := errorText(errors.New("ingest answered: key " + fakeAWSKey + " is not allowed")); strings.Contains(got, fakeAWSKey) ||
		!(strings.Contains(got, "SETDRIFT_REDACTED") || strings.Contains(got, "looked like it held a credential")) {
		t.Fatalf("errorText kept the credential: %q", got)
	}
}

// check that a send delivered with a note that quotes a credential never logs it
func TestSentNoteCredentialNotLogged(t *testing.T) {
	dest := &headerDest{url: malformedHeader(t, "key "+fakeAWSKey)}
	dest.outcome, dest.err = Delivered, dest.get(context.Background())
	a, _ := newTestAgent(t, dest)
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	if len(dest.got) == 0 {
		t.Fatal("nothing was sent")
	}
	if strings.Contains(logs.String(), fakeAWSKey) || !strings.Contains(logs.String(), "error (textproto.ProtocolError)") {
		t.Fatalf("want the note left out:\n%s", logs.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
