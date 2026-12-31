// Package agentconformance holds what an ingest must do for the SetDrift agent: a fake ingest that answers as the agent expects, and Run, a suite that checks any ingest the same way
// the fake speaks protocol v1alpha1 (pkg/agentprotocol) over mutual TLS with its own CA, the engine's agent tests run against it
// its for tests only, import it from _test.go files so it never reaches a binary
package agentconformance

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
	"strings"
	"sync"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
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
	// HealthStatus answers health reports with this status instead of taking them
	HealthStatus int
	// a status to answer both recovery endpoints with, 0 recovers
	RecoverStatus int
	// answers both recovery endpoints 404, as an ingest from before recovery does
	NoRecover bool
	// a Retry-After header sent with Status, RenewStatus and RecoverStatus, empty sends none
	RetryAfter string
	// refuses to renew for a key other than the client certificate's, as an ingest whose key change is broken would
	RefuseNewKeys bool
	// a body to answer a valid enrollment with, status 200 and the token burned, empty answers normally
	EnrollBody string
	// how many enrollment requests came in, valid or not
	EnrollRequests int
	// a base URL every request is redirected to with RedirectCode, empty answers normally
	Redirect     string
	RedirectCode int

	// the values PathReportedValues answers with, reported.go
	Reported []agentprotocol.ReportedValue
	// MarkKey is the cluster's mark key the fake answers with the list
	MarkKey agentprotocol.MarkKey

	Mu        sync.Mutex
	Snapshots []Request
	// how many snapshots came again with an id already stored
	Duplicates int
	Health     []map[string]any
	// asks for a snapshot in the answer to the next health report, then is cleared, set under Mu
	SnapshotNow bool
	Enrolls     int
	Renewals    int
	Recovers    int
	// how many recovery challenges and recoveries came in, valid or not
	RecoverRequests int
	// the public keys certified so far, the last one current
	Keys []ed25519.PublicKey

	caKey  ed25519.PrivateKey
	caCert *x509.Certificate
	serial int64
	// the SHA-256 of each stored snapshot by id, to tell a repeat from an id used again for other bytes
	stored map[string][32]byte
	// the open recovery nonces and when each expires, each taken once
	nonces map[string]time.Time
}

// New starts the fake with a token and a certificate lifetime, and stops it when the test ends
func New(t *testing.T, token string, ttl time.Duration) *Ingest {
	t.Helper()
	in := &Ingest{Token: token, CertTTL: ttl, serial: 10, stored: map[string][32]byte{}, nonces: map[string]time.Time{}}
	_, in.caKey, _ = ed25519.GenerateKey(rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "acme test ingest CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, in.caKey.Public(), in.caKey)
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	in.caCert, _ = x509.ParseCertificate(der)
	in.CAPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	// the server certificate, for 127.0.0.1, signed by the CA
	_, sk, _ := ed25519.GenerateKey(rand.Reader)
	stmpl := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "ingest"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(24 * time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	sder, err := x509.CreateCertificate(rand.Reader, stmpl, in.caCert, sk.Public(), in.caKey)
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	pool := x509.NewCertPool()
	pool.AddCert(in.caCert)
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+agentprotocol.PathEnroll, in.enroll)
	mux.HandleFunc("POST "+agentprotocol.PathRenew, in.renew)
	mux.HandleFunc("POST "+agentprotocol.PathSnapshots, in.snapshots)
	mux.HandleFunc("POST "+agentprotocol.PathHealth, in.health)
	mux.HandleFunc("POST "+agentprotocol.PathRecoverChallenge, in.recoverChallenge)
	mux.HandleFunc("POST "+agentprotocol.PathRecover, in.recover)
	mux.HandleFunc("POST "+agentprotocol.PathReportedValues, in.reportedValues)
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

// RootCAs gives a pool with the fake's CA, for a client checking its server certificate
func (in *Ingest) RootCAs() *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(in.CAPEM)
	return pool
}

// NewToken replaces the token enroll takes with a new one and gives it back, so a test can enroll again
func (in *Ingest) NewToken() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	in.Token = "acme-" + base64.RawURLEncoding.EncodeToString(b)
	return in.Token
}

// Target gives the fake as a target for Run
func (in *Ingest) Target() Target {
	return Target{URL: in.URL(), RootCAs: in.RootCAs(), Token: func(*testing.T) string { return in.NewToken() }}
}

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
	var req agentprotocol.EnrollRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	in.EnrollRequests++
	pub, ok := key(req.PublicKey)
	if req.Token != in.Token || in.Token == "" || !ok || req.Fingerprint == "" {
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
	_ = json.NewEncoder(w).Encode(agentprotocol.Enrolled{ClusterID: "cl-acme", OrgID: "org-acme", Certificate: cert, CA: string(in.CAPEM)})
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
	var req agentprotocol.RenewRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	pub, ok := key(req.PublicKey)
	if peer(r) == nil || !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if in.RenewStatus != 0 {
		in.answer(w, in.RenewStatus)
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
	_ = json.NewEncoder(w).Encode(agentprotocol.Renewed{Certificate: cert})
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
		in.answer(w, in.Status)
		return
	}
	// a newer snapshot schema waits in the agent's buffer, anything else isnt a snapshot
	if ct := r.Header.Get("Content-Type"); ct != agentprotocol.ContentType {
		code := http.StatusBadRequest
		if strings.HasPrefix(ct, "application/vnd.setdrift.snapshot.") {
			code = http.StatusConflict
		}
		w.WriteHeader(code)
		return
	}
	id := r.Header.Get(agentprotocol.HeaderSnapshotID)
	if r.Header.Get("Content-Encoding") != agentprotocol.ContentEncoding || id == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	z, _ := io.ReadAll(r.Body)
	raw, err := snapshot.Decompress(z)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	sig, _ := base64.StdEncoding.DecodeString(r.Header.Get(agentprotocol.HeaderSignature))
	sum := sha256.Sum256(raw)
	if !ed25519.Verify(pub, sum[:], sig) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	// a repeat is delivered already, an id used again for other bytes is taken for review, both count as delivered
	if prev, ok := in.stored[id]; ok {
		in.Duplicates++
		if prev != sum {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	in.stored[id] = sum
	in.Snapshots = append(in.Snapshots, Request{ID: id, Signature: r.Header.Get(agentprotocol.HeaderSignature),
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
	if in.HealthStatus != 0 {
		in.answer(w, in.HealthStatus)
		return
	}
	in.Health = append(in.Health, h)
	if in.SnapshotNow {
		// asked once, as ingest does
		in.SnapshotNow = false
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(agentprotocol.HealthReply{SnapshotNow: true})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// answer writes a status set by a test, with RetryAfter when its set
func (in *Ingest) answer(w http.ResponseWriter, code int) {
	if in.RetryAfter != "" {
		w.Header().Set("Retry-After", in.RetryAfter)
	}
	w.WriteHeader(code)
}

// recoverable answers a recovery request a test set up to fail, true when it did
func (in *Ingest) recoverable(w http.ResponseWriter) bool {
	in.RecoverRequests++
	if in.NoRecover {
		w.WriteHeader(http.StatusNotFound)
		return false
	}
	if in.RecoverStatus != 0 {
		in.answer(w, in.RecoverStatus)
		return false
	}
	return true
}

func (in *Ingest) recoverChallenge(w http.ResponseWriter, r *http.Request) {
	var req agentprotocol.RecoverChallengeRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	if !in.recoverable(w) {
		return
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	nonce := base64.StdEncoding.EncodeToString(b)
	expires := time.Now().Add(5 * time.Minute)
	// an unknown cluster gets a nonce too, never kept, so the answer doesnt tell which clusters exist
	if req.ClusterID == "cl-acme" {
		in.nonces[nonce] = expires
	}
	_ = json.NewEncoder(w).Encode(agentprotocol.RecoverChallenge{Nonce: nonce, ExpiresAt: expires.UTC().Format(time.RFC3339)})
}

func (in *Ingest) recover(w http.ResponseWriter, r *http.Request) {
	var req agentprotocol.RecoverRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	in.Mu.Lock()
	defer in.Mu.Unlock()
	if !in.recoverable(w) {
		return
	}
	// the nonce is taken whatever comes next, so a refused try cant be repeated
	expires, open := in.nonces[req.Nonce]
	delete(in.nonces, req.Nonce)
	pub, ok := key(req.PublicKey)
	sig, _ := base64.StdEncoding.DecodeString(req.Signature)
	enrolled := len(in.Keys) > 0 && pub.Equal(in.Keys[len(in.Keys)-1])
	if !open || time.Now().After(expires) || !ok || !enrolled || req.ClusterID != "cl-acme" ||
		!ed25519.Verify(pub, agentprotocol.RecoverMessage(req.ClusterID, req.Nonce), sig) {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	in.Recovers++
	cert, err := in.issue(pub)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_ = json.NewEncoder(w).Encode(agentprotocol.Enrolled{ClusterID: "cl-acme", OrgID: "org-acme", Certificate: cert, CA: string(in.CAPEM)})
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
