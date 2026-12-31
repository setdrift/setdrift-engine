// errors from ingest that quote a credential it sent are never logged

package gatekeeper

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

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

// headerUplink is the gatekeeper's uplink with health reports that reach a server with a malformed header line
type headerUplink struct {
	Uplink
	url string
}

func (u *headerUplink) ReportHealth(ctx context.Context, _ agentprotocol.Health) (agentprotocol.HealthReply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.url, nil)
	if err != nil {
		return agentprotocol.HealthReply{}, err
	}
	res, err := http.DefaultClient.Do(req)
	if err == nil {
		_ = res.Body.Close()
	}
	return agentprotocol.HealthReply{}, err
}

// fakeBearer is shaped like a bearer token, which the contract's detector doesn't know, put together here so no file holds it whole
var fakeBearer = "Bearer " + "acme" + strings.Repeat("Z", 32)

// check that a health report whose answer quotes a token in a malformed header line never logs it, one the detector knows or not
func TestHealthHeaderCredentialNotLogged(t *testing.T) {
	for _, token := range []string{fakeKey, fakeBearer} {
		if token == fakeBearer && contract.Detect(token) != "" {
			t.Fatal("the detector knows the bearer token, the test proves less than it says")
		}
		fake := agentconformance.New(t, "acme-token", time.Hour)
		r := start(t, fake, t.TempDir(), "")
		u := &headerUplink{Uplink: r.gate.Uplink, url: malformedHeader(t, "key "+token)}
		if _, err := u.ReportHealth(context.Background(), agentprotocol.Health{}); err == nil || !strings.Contains(err.Error(), token) {
			t.Fatalf("the client's error doesn't quote the header line, the test proves nothing: %v", err)
		}
		r.gate.Uplink = u
		r.gate.Tick(context.Background())
		if strings.Contains(r.log.String(), token) || strings.Contains(r.log.String(), "acme"+"ZZZZ") {
			t.Fatalf("the token was logged:\n%s", r.log)
		}
		if !strings.Contains(r.log.String(), "health report failed") || !strings.Contains(r.log.String(), "transport connection broken: error (textproto.ProtocolError)") {
			t.Fatalf("want the warning with the header line cut:\n%s", r.log)
		}
	}
}

// check that a send whose error quotes a bearer token keeps none of it for health or the log
func TestFailCutsHeaderLine(t *testing.T) {
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	r.gate.fail("send", errors.New(`Post "https://ingest.acme.test/v1/snapshots": net/http: HTTP/1.x transport connection broken: malformed MIME header line: "`+fakeBearer+`"`))
	if h := r.gate.Health().LastError; strings.Contains(h, "acme"+"ZZZZ") || strings.Contains(r.log.String(), "acme"+"ZZZZ") {
		t.Fatalf("the token was kept: %q\n%s", h, r.log)
	}
}

// check that an error holding a bearer token, a shape the contract doesnt know, is left out of the log and health text
func TestErrorTextUnknownTokenShape(t *testing.T) {
	bearer := "Bearer " + "acmeshopfakevalue" + "0123456789"
	if contract.Detect(bearer) != "" {
		t.Skip("the contract knows the shape now")
	}
	if got := errorText(errors.New("ingest refused this agent's identity (401): invalid " + bearer)); strings.Contains(got, "acmeshopfakevalue") {
		t.Fatal("errorText kept the token")
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
