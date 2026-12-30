// checks that no byte a server or a proxy sends reaches an error or a log line, with a planted marker in every part of an answer

package uplink

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// marker is planted in the answers, no error or log line may hold it in any case
const marker = "SDMARKER"

// markedReplies gives one raw answer for each place in an answer net/http or SetDrift could quote
// each takes the request's body, which an echoing proxy sends back
func markedReplies() map[string]func(req []byte) string {
	fixed := func(s string) func([]byte) string { return func([]byte) string { return s } }
	answer := func(status, body string) func([]byte) string {
		return fixed("HTTP/1.1 " + status + "\r\nContent-Length: " + strconv.Itoa(len(body)) + "\r\nConnection: close\r\n\r\n" + body)
	}
	out := map[string]func([]byte) string{
		"status line":       fixed(marker + "\r\n\r\n"),
		"status code":       fixed("HTTP/1.1 " + marker + " OK\r\n\r\n"),
		"version":           fixed("HTTP/" + marker + " 200 OK\r\n\r\n"),
		"header line":       fixed("HTTP/1.1 200 OK\r\n" + marker + "\r\n\r\n"),
		"content length":    fixed("HTTP/1.1 200 OK\r\nContent-Length: x" + marker + "\r\n\r\n"),
		"content lengths":   fixed("HTTP/1.1 200 OK\r\nContent-Length: 1\r\nContent-Length: " + marker + "\r\n\r\n"),
		"transfer encoding": fixed("HTTP/1.1 200 OK\r\nTransfer-Encoding: " + marker + "\r\n\r\n"),
		"location":          fixed("HTTP/1.1 302 Found\r\nLocation: http://[" + marker + "\r\nContent-Length: 0\r\n\r\n"),
		"trailer":           fixed("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n1\r\n{\r\n0\r\n" + marker + "\r\n\r\n"),
		"chunk size":        fixed("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n" + marker + "\r\n"),
		"cut body":          fixed("HTTP/1.1 200 OK\r\nContent-Length: 999\r\n\r\n{\"cluster_id\":\"" + marker),
		"not JSON":          answer("200 OK", marker),
		"wrong type":        answer("200 OK", `{"snapshot_now":"`+marker+`","cluster_id":{"`+marker+`":1},"certificate":["`+marker+`"],"values":"`+marker+`"}`),
		"bad certificate":   answer("200 OK", `{"cluster_id":"c1","certificate":"`+marker+`","ca":"`+marker+`"}`),
		"not an id":         answer("200 OK", `{"cluster_id":"`+marker+` c1","org_id":"o1"}`),
		"echoed status": func(req []byte) string {
			return "HTTP/1.1 " + strings.ReplaceAll(string(req), " ", "") + " OK\r\n\r\n"
		},
		"echoed header": func(req []byte) string {
			return "HTTP/1.1 200 OK\r\nContent-Length: " + string(req) + "\r\n\r\n"
		},
	}
	out["certificate URI"] = answer("200 OK", `{"cluster_id":"c1","certificate":`+uriCertificate()+`}`)
	for _, status := range []string{"202", "302", "400", "401", "403", "404", "409", "413", "429", "500", "503"} {
		out["status "+status] = answer(status+" "+marker, `{"error":"`+marker+`"}`)
		out["plain "+status] = answer(status+" "+marker, marker)
	}
	return out
}

// uriCertificate gives, as a JSON string, a PEM certificate whose URI name doesn't parse, x509's error quotes it
func uriCertificate() string {
	san, err := asn1.Marshal([]asn1.RawValue{{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte("://" + marker)}})
	if err != nil {
		panic(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), ExtraExtensions: []pkix.Extension{{Id: asn1.ObjectIdentifier{2, 5, 29, 17}, Value: san}}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		panic(err)
	}
	out, err := json.Marshal(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	if err != nil {
		panic(err)
	}
	return string(out)
}

// rawServer answers every connection with reply's bytes, whatever they are
func rawServer(t *testing.T, reply func([]byte) string) string {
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
			go func() {
				defer func() { _ = c.Close() }()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				body, _ := io.ReadAll(req.Body)
				_, _ = c.Write([]byte(reply(body)))
			}()
		}
	}()
	return "http://" + l.Addr().String()
}

// markedCalls runs every call that reaches ingest against url and gives back what each said, errors and log lines
func markedCalls(t *testing.T, url string, roots *x509.CertPool) map[string]string {
	t.Helper()
	ctx := context.Background()
	tokenFile := filepath.Join(t.TempDir(), "token")
	// the token holds the marker too, an echoing proxy sends it back
	if err := os.WriteFile(tokenFile, []byte(marker+"token"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	newIngest := func() *Ingest {
		return &Ingest{URL: url, RootCAs: roots, TokenFile: tokenFile, Store: &MemoryStore{}, Now: time.Now, cert: &tls.Certificate{},
			Log: slog.New(slog.NewTextHandler(&log, nil)), HasCredential: func(string) bool { return false },
			Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	}
	out := map[string]string{}
	said := func(call string, err error) {
		if err != nil {
			out[call] = err.Error()
		}
	}
	said("enroll", newIngest().enroll(ctx, &State{Key: key}))
	said("renew", newIngest().renew(ctx, &State{Key: key, ClusterID: "c1"}, key))
	said("recover", newIngest().recover(ctx, &State{Key: key, ClusterID: "c1"}))
	_, err = newIngest().Send(ctx, Entry{ID: "s1", Body: []byte("x")})
	said("send", err)
	_, err = newIngest().ReportHealth(ctx, agentprotocol.Health{})
	said("health", err)
	newIngest().Reported(ctx)
	out["log"] = log.String()
	return out
}

func checkMarker(t *testing.T, said map[string]string) {
	t.Helper()
	for call, text := range said {
		if strings.Contains(strings.ToUpper(text), marker) {
			t.Errorf("%s kept what the server sent: %s", call, text)
		}
	}
}

// check that no part of an answer reaches an error or a log line of any call
func TestAnswerBytesNeverShown(t *testing.T) {
	for name, reply := range markedReplies() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMarker(t, markedCalls(t, rawServer(t, reply), nil))
		})
	}
}

// check that the names in a server's certificate, which x509's errors quote, never show either
func TestCertificateNamesNeverShown(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{marker + ".acme.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(http.NotFoundHandler())
	s.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	s.Config.ErrorLog = slog.NewLogLogger(slog.NewTextHandler(io.Discard, nil), slog.LevelError)
	s.StartTLS()
	defer s.Close()
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	// by name, x509 quotes the certificate's names only for a name
	said := markedCalls(t, strings.Replace(s.URL, "127.0.0.1", "localhost", 1), roots)
	checkMarker(t, said)
	if !strings.Contains(said["send"], "the server's certificate is for another name") {
		t.Errorf("want the certificate failure named: %s", said["send"])
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
