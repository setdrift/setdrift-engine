// checks that no byte of an answer from the gatekeeper's address reaches the collector's errors

package agent

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// check that a broken answer's status line or headers never show in a send's or a snapshot request's error
func TestGateKeepsNoAnswerBytes(t *testing.T) {
	const marker = "SDMARKER"
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("acme-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, reply := range []string{
		marker + "\r\n\r\n",
		"HTTP/1.1 " + marker + " OK\r\n\r\n",
		"HTTP/1.1 200 OK\r\n" + marker + "\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: x" + marker + "\r\n\r\n",
		"HTTP/1.1 302 Found\r\nLocation: http://[" + marker + "\r\nContent-Length: 0\r\n\r\n",
	} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err == nil {
					_, _ = io.Copy(io.Discard, req.Body)
					_, _ = io.WriteString(c, reply)
				}
				_ = c.Close()
			}
		}()
		g := &Gate{Address: l.Addr().String(), TokenFile: token}
		_, sent := g.Send(context.Background(), Entry{ID: "s1", Body: []byte("x")})
		_, asked := g.SnapshotRequested(context.Background())
		for _, err := range []error{sent, asked} {
			if err == nil || strings.Contains(err.Error(), marker) {
				t.Errorf("%q: got %v", reply[:8], err)
			}
		}
		_ = l.Close()
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
