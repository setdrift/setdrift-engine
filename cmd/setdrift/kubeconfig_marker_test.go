// checks that no byte an API server or a proxy sends reaches checkReachable's message

package main

import (
	"bufio"
	"context"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"k8s.io/client-go/rest"
)

// check that each part of an answer to the first request, planted with a marker, stays out of the message
func TestUnreachableKeepsNoAnswerBytes(t *testing.T) {
	const marker = "SDMARKER"
	answer := func(status, header, body string) string {
		return "HTTP/1.1 " + status + "\r\n" + header + "Content-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n" + body
	}
	replies := map[string]string{
		"status line":        marker + "\r\n\r\n",
		"status code":        "HTTP/1.1 " + marker + " OK\r\n\r\n",
		"version":            "HTTP/" + marker + " 200 OK\r\n\r\n",
		"header line":        "HTTP/1.1 200 OK\r\n" + marker + "\r\n\r\n",
		"content length":     "HTTP/1.1 200 OK\r\nContent-Length: x" + marker + "\r\n\r\n",
		"transfer encoding":  "HTTP/1.1 200 OK\r\nTransfer-Encoding: " + marker + "\r\n\r\n",
		"location":           "HTTP/1.1 302 Found\r\nLocation: http://[" + marker + "\r\nContent-Length: 0\r\n\r\n",
		"redirected":         answer("302 Found", "Location: http://127.0.0.1:1/"+marker+"\r\n", ""),
		"redirected name":    answer("302 Found", "Location: http://"+marker+".invalid/\r\n", ""),
		"chunk size":         "HTTP/1.1 500 Error\r\nTransfer-Encoding: chunked\r\n\r\n" + marker + "\r\n",
		"credentials words":  "HTTP/1.1 getting credentials: " + marker + "\r\n\r\n",
		"status body":        answer("500 "+marker, "Content-Type: application/json\r\n", `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"getting credentials: `+marker+`","reason":"`+marker+`","code":500}`),
		"credentials header": "HTTP/1.1 200 OK\r\ngetting credentials " + marker + "\r\n\r\n",
		"echoed token":       "",
	}
	for _, status := range []string{"400", "401", "403", "404", "418", "429", "500", "502", "503", "504"} {
		replies["plain "+status] = answer(status+" "+marker, "", marker)
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Close() }()
			go func() {
				for {
					c, err := l.Accept()
					if err != nil {
						return
					}
					req, err := http.ReadRequest(bufio.NewReader(c))
					if err == nil {
						out := reply
						// a proxy that echoes the Authorization header back in a broken status line
						if out == "" {
							out = "HTTP/1.1 " + strings.ReplaceAll(req.Header.Get("Authorization"), " ", "") + " OK\r\n\r\n"
						}
						_, _ = io.WriteString(c, out)
					}
					_ = c.Close()
				}
			}()
			// invoking checkReachable, its defined in kubeconfig.go
			err = checkReachable(context.Background(), &kubeContext{name: "prod", config: &rest.Config{Host: "http://" + l.Addr().String(), BearerToken: marker + "token"}})
			if err == nil || strings.Contains(strings.ToUpper(err.Error()), marker) {
				t.Errorf("got %v", err)
			}
		})
	}
	// the names in the server's certificate, which x509's error quotes
	t.Run("certificate", func(t *testing.T) {
		s := httptest.NewTLSServer(http.NotFoundHandler())
		defer s.Close()
		ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw})
		// the certificate is trusted and for example.com, asked for under another name, which x509's error answers with its own
		err := checkReachable(context.Background(), &kubeContext{name: "prod", config: &rest.Config{Host: s.URL,
			TLSClientConfig: rest.TLSClientConfig{CAData: ca, ServerName: "shop.acme.test"}}})
		if err == nil || !strings.Contains(err.Error(), "can't trust the API server") || strings.Contains(err.Error(), "example.com") {
			t.Errorf("got %v", err)
		}
	})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
