// Package agenttest has a fake SetDrift ingest for tests, speaking protocol v1alpha1 over mutual TLS with its own CA
package agenttest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// Request is one snapshot the fake received, decompressed
type Request struct {
	ID, Signature, ContentType, Encoding string
	// the uncompressed protobuf
	Body []byte
}

// Ingest is the fake, tests read and set its fields under Mu
type Ingest struct {
	Server *httptest.Server
	// the CA as PEM, for the agent's RootCAs
	CAPEM []byte
	// the token enroll takes once
	Token string
	// how long issued certificates last
	CertTTL time.Duration
	// a status to answer /v1/snapshots with, 0 checks and stores
	Status int
	// a status to answer /v1/renew with, 0 renews
	RenewStatus int
	// refuses to renew for a key other than the client certificate's, as an ingest whose key change is broken would
	RefuseNewKeys bool
	// a body to answer a valid enrollment with, status 200 and the token burned, empty answers normally
	EnrollBody string
	// how many enrollment requests came in, valid or not
	EnrollRequests int
	// a base URL every request is redirected to with RedirectCode, empty answers normally
	Redirect     string
	RedirectCode int

	Mu        sync.Mutex
	Snapshots []Request
	Health    []map[string]any
	Enrolls   int
	Renewals  int
	// the public keys certified so far, the last one current
	Keys []ed25519.PublicKey

	caKey  ed25519.PrivateKey
	caCert *x509.Certificate
	serial int64
}

// New starts the fake with a token and a certificate lifetime, and stops it when the test ends
func New(t *testing.T, token string, ttl time.Duration) *Ingest {
	t.Helper()
	in := &Ingest{Token: token, CertTTL: ttl, serial: 10}
	_, in.caKey, _ = ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "acme test ingest CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, in.caKey.Public(), in.caKey)
	if err != nil {
		t.Fatal(err)
	}
	in.caCert, _ = x509.ParseCertificate(der)
	in.CAPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	// the server certificate, for 127.0.0.1, signed by the CA
	_, sk, _ := ed25519.GenerateKey(rand.Reader)
	stmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "ingest"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	sder, err := x509.CreateCertificate(rand.Reader, stmpl, in.caCert, sk.Public(), in.caKey)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(in.caCert)
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enroll", in.enroll)
	mux.HandleFunc("POST /v1/renew", in.renew)
	mux.HandleFunc("POST /v1/snapshots", in.snapshots)
	mux.HandleFunc("POST /v1/health", in.health)
	in.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in.Mu.Lock()
		to, code := in.Redirect, in.RedirectCode
		in.Mu.Unlock()
		if to != "" {
			http.Redirect(w, r, to+r.URL.Path, code)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	in.Server.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientCAs: pool, ClientAuth: tls.VerifyClientCertIfGiven,
		Certificates: []tls.Certificate{{Certificate: [][]byte{sder}, PrivateKey: sk}}}
	in.Server.StartTLS()
	t.Cleanup(in.Server.Close)
	return in
}

// URL gives the fake's base URL
func (in *Ingest) URL() string { return in.Server.URL }

// issue makes a certificate for the key, CN the cluster and O the org
func (in *Ingest) issue(pub ed25519.PublicKey) (string, error) {
	in.serial++
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(in.serial), Subject: pkix.Name{CommonName: "cl-acme", Organization: []string{"org-acme"}},
		// backdated for clock skew, as real CAs do, which the agent's renewal timing must allow for
		NotBefore: time.Now().Add(-5 * time.Minute), NotAfter: time.Now().Add(in.CertTTL), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		KeyUsage: x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, in.caCert, pub, in.caKey)
	if err != nil {
		return "", err
	}
	in.Keys = append(in.Keys, pub)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), nil
}

// key decodes a base64 raw public key
func key(s string) (ed25519.PublicKey, bool) {
	b, err := base64.StdEncoding.DecodeString(s)
	return ed25519.PublicKey(b), err == nil && len(b) == ed25519.PublicKeySize
}

func (in *Ingest) enroll(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	_ = json.NewDecoder(r.Body).Decode(&req)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	in.EnrollRequests++
	pub, ok := key(req["public_key"])
	if req["token"] != in.Token || in.Token == "" || !ok || req["fingerprint"] == "" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	// the token is burned on success
	in.Token = ""
	if in.EnrollBody != "" {
		_, _ = w.Write([]byte(in.EnrollBody))
		return
	}
	in.Enrolls++
	cert, err := in.issue(pub)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"cluster_id": "cl-acme", "org_id": "org-acme", "certificate": cert, "ca": string(in.CAPEM)})
}

// peer gives the client certificate's key, nil without one
func peer(r *http.Request) ed25519.PublicKey {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return nil
	}
	pub, _ := r.TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	return pub
}

func (in *Ingest) renew(w http.ResponseWriter, r *http.Request) {
	var req map[string]string
	_ = json.NewDecoder(r.Body).Decode(&req)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	pub, ok := key(req["public_key"])
	if peer(r) == nil || !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if in.RenewStatus != 0 {
		w.WriteHeader(in.RenewStatus)
		return
	}
	if in.RefuseNewKeys && !pub.Equal(peer(r)) {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	in.Renewals++
	cert, err := in.issue(pub)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"certificate": cert})
}

func (in *Ingest) snapshots(w http.ResponseWriter, r *http.Request) {
	in.Mu.Lock()
	defer in.Mu.Unlock()
	pub := peer(r)
	if pub == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if in.Status != 0 {
		w.WriteHeader(in.Status)
		return
	}
	z, _ := io.ReadAll(r.Body)
	raw, err := snapshot.Decompress(z)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sig, _ := base64.StdEncoding.DecodeString(r.Header.Get("X-SetDrift-Signature"))
	sum := sha256.Sum256(raw)
	if !ed25519.Verify(pub, sum[:], sig) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	in.Snapshots = append(in.Snapshots, Request{ID: r.Header.Get("X-SetDrift-Snapshot-Id"), Signature: r.Header.Get("X-SetDrift-Signature"),
		ContentType: r.Header.Get("Content-Type"), Encoding: r.Header.Get("Content-Encoding"), Body: raw})
	w.WriteHeader(http.StatusCreated)
}

func (in *Ingest) health(w http.ResponseWriter, r *http.Request) {
	var h map[string]any
	_ = json.NewDecoder(r.Body).Decode(&h)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	if peer(r) == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	in.Health = append(in.Health, h)
	w.WriteHeader(http.StatusNoContent)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
