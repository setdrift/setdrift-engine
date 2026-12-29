// errors from ingest that quote a credential it sent are never logged

package gatekeeper

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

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

// check that a health report whose answer quotes a credential in a malformed header line never logs it
func TestHealthHeaderCredentialNotLogged(t *testing.T) {
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	u := &headerUplink{Uplink: r.gate.Uplink, url: malformedHeader(t, "key "+fakeKey)}
	if _, err := u.ReportHealth(context.Background(), agentprotocol.Health{}); err == nil || !strings.Contains(err.Error(), fakeKey) {
		t.Fatalf("the client's error doesn't quote the header line, the test proves nothing: %v", err)
	}
	r.gate.Uplink = u
	r.gate.Tick(context.Background())
	if strings.Contains(r.log.String(), fakeKey) {
		t.Fatalf("the credential was logged:\n%s", r.log)
	}
	if !strings.Contains(r.log.String(), "health report failed") || !strings.Contains(r.log.String(), "looked like it held a credential") {
		t.Fatalf("want the warning with the plain message:\n%s", r.log)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
