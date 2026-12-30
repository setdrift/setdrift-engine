// checks an ingest answers each request the way the agent reads it, over the wire, so an ingest can be tested without running the agent

package agentconformance

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Target is an ingest for Run to check
type Target struct {
	// the base URL, like https://ingest.example.com
	URL string
	// the CAs trusted for the ingest's server certificate, nil means the system roots
	RootCAs *x509.CertPool
	// gives a new one-time enrollment token on each call, for a cluster not enrolled yet
	Token func(t *testing.T) string
	// skips the recovery checks, for an ingest that doesnt offer token-free recovery yet
	NoRecovery bool
}

// Run checks the target enrolls, takes signed snapshots, renews and rotates keys, recovers without a token, and refuses what the agent expects refused, each as a subtest
// later steps need the earlier ones, so a failed enrollment or renewal stops the run
func Run(t *testing.T, tg Target) {
	t.Helper()
	c := &client{target: tg}
	key := newKey(t)
	var cl agentprotocol.Enrolled

	t.Run("enroll refuses a bad token", func(t *testing.T) {
		code, _ := c.post(t, nil, agentprotocol.PathEnroll, enrollRequest("acme-not-a-token", key))
		want(t, code, http.StatusUnauthorized)
	})
	token := tg.Token(t)
	if !t.Run("enroll", func(t *testing.T) {
		code, body := c.post(t, nil, agentprotocol.PathEnroll, enrollRequest(token, key))
		want(t, code, http.StatusOK)
		if err := json.Unmarshal(body, &cl); err != nil {
			t.Fatalf("enroll answer is not JSON: %s", redact.Scrub(err))
		}
		if cl.ClusterID == "" || cl.OrgID == "" || cl.CA == "" {
			t.Fatalf("enroll answer misses cluster_id, org_id or ca: %+v", cl)
		}
		checkCert(t, cl.Certificate, key)
	}) {
		return
	}
	t.Run("enroll refuses a used token", func(t *testing.T) {
		code, _ := c.post(t, nil, agentprotocol.PathEnroll, enrollRequest(token, newKey(t)))
		want(t, code, http.StatusUnauthorized)
	})
	id := identity{cert: tlsCert(t, cl.Certificate, key)}

	t.Run("health", func(t *testing.T) {
		code, _ := c.post(t, &id, agentprotocol.PathHealth, agentprotocol.Health{AgentVersion: "v0.5.0", LastSnapshotAt: time.Now().UTC().Format(time.RFC3339)})
		want(t, code, http.StatusNoContent, http.StatusOK)
	})

	chain := snapshot.Chain{Fingerprint: "acme-shop-fingerprint", Sequence: 1, ClusterID: cl.ClusterID, OrgID: cl.OrgID}
	first := newSnapshot(t, chain)
	t.Run("snapshot", func(t *testing.T) {
		want(t, c.send(t, &id, first, agentprotocol.ContentType, key), http.StatusCreated, http.StatusOK)
	})
	t.Run("snapshot sent again", func(t *testing.T) {
		want(t, c.send(t, &id, first, agentprotocol.ContentType, key), http.StatusOK)
	})
	t.Run("snapshot id used again for other bytes", func(t *testing.T) {
		// delivered in the agent's eyes, held for review by ingest
		other := newSnapshotID(t, chain, first.id)
		if bytes.Equal(other.raw, first.raw) {
			t.Fatal("the second snapshot has the same bytes")
		}
		want(t, c.send(t, &id, other, agentprotocol.ContentType, key), http.StatusAccepted)
	})
	t.Run("snapshot with a bad signature", func(t *testing.T) {
		next := chain
		next.Sequence, next.Previous = 2, snapshot.SHA256(first.raw)
		want(t, c.send(t, &id, newSnapshot(t, next), agentprotocol.ContentType, newKey(t)), http.StatusForbidden)
	})
	t.Run("snapshot of another media type", func(t *testing.T) {
		want(t, c.send(t, &id, newSnapshot(t, chain), "application/octet-stream", key), http.StatusBadRequest)
	})
	t.Run("snapshot of a newer schema", func(t *testing.T) {
		want(t, c.send(t, &id, newSnapshot(t, chain), "application/vnd.setdrift.snapshot.v9+protobuf", key), http.StatusConflict)
	})
	t.Run("snapshot without a client certificate", func(t *testing.T) {
		// an ingest may also end the handshake, which the agent cant take for delivered either
		if code, err := c.sendNoCert(t, first); err == nil {
			want(t, code, http.StatusUnauthorized, http.StatusForbidden)
		}
	})

	if !t.Run("renew", func(t *testing.T) {
		code, body := c.post(t, &id, agentprotocol.PathRenew, agentprotocol.RenewRequest{PublicKey: publicKey(key)})
		want(t, code, http.StatusOK)
		var r agentprotocol.Renewed
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("renew answer is not JSON: %s", redact.Scrub(err))
		}
		checkCert(t, r.Certificate, key)
		id.cert = tlsCert(t, r.Certificate, key)
	}) {
		return
	}
	// the key ingest holds as enrolled, which recovery must use
	enrolled := key
	t.Run("renew with a new key", func(t *testing.T) {
		next := newKey(t)
		code, body := c.post(t, &id, agentprotocol.PathRenew, agentprotocol.RenewRequest{PublicKey: publicKey(next)})
		want(t, code, http.StatusOK)
		var r agentprotocol.Renewed
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("renew answer is not JSON: %s", redact.Scrub(err))
		}
		checkCert(t, r.Certificate, next)
		// ingest holds the new key as enrolled from here, whatever the send below does
		enrolled = next
		// the next snapshot is signed by the new key and sent with its certificate
		rotated := identity{cert: tlsCert(t, r.Certificate, next)}
		c2 := chain
		c2.Sequence, c2.Previous = 2, snapshot.SHA256(first.raw)
		want(t, c.send(t, &rotated, newSnapshot(t, c2), agentprotocol.ContentType, next), http.StatusCreated, http.StatusOK)
	})

	if tg.NoRecovery {
		return
	}

	t.Run("recover challenge for an unknown cluster", func(t *testing.T) {
		// answered like a known one, so the endpoint doesnt tell which clusters exist
		if c.challenge(t, uuid.NewString()) == "" {
			t.Fatal("no nonce")
		}
	})
	t.Run("recover with a key not enrolled", func(t *testing.T) {
		nonce := c.challenge(t, cl.ClusterID)
		code, _ := c.post(t, nil, agentprotocol.PathRecover, recoverRequest(cl.ClusterID, nonce, newKey(t)))
		want(t, code, http.StatusUnauthorized)
	})
	var nonce string
	t.Run("recover", func(t *testing.T) {
		nonce = c.challenge(t, cl.ClusterID)
		code, body := c.post(t, nil, agentprotocol.PathRecover, recoverRequest(cl.ClusterID, nonce, enrolled))
		want(t, code, http.StatusOK)
		var r agentprotocol.Enrolled
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("recover answer is not JSON: %s", redact.Scrub(err))
		}
		if r.ClusterID != cl.ClusterID || r.OrgID != cl.OrgID || r.CA == "" {
			t.Fatalf("recover answered cluster %q org %q, want %q %q, and a ca", r.ClusterID, r.OrgID, cl.ClusterID, cl.OrgID)
		}
		checkCert(t, r.Certificate, enrolled)
	})
	t.Run("recover with a used nonce", func(t *testing.T) {
		code, _ := c.post(t, nil, agentprotocol.PathRecover, recoverRequest(cl.ClusterID, nonce, enrolled))
		want(t, code, http.StatusUnauthorized)
	})
}

// challenge asks for a recovery nonce and gives it back
func (c *client) challenge(t *testing.T, clusterID string) string {
	t.Helper()
	code, body := c.post(t, nil, agentprotocol.PathRecoverChallenge, agentprotocol.RecoverChallengeRequest{ClusterID: clusterID})
	want(t, code, http.StatusOK)
	var ch agentprotocol.RecoverChallenge
	if err := json.Unmarshal(body, &ch); err != nil {
		t.Fatalf("challenge answer is not JSON: %s", redact.Scrub(err))
	}
	return ch.Nonce
}

// recoverRequest signs the nonce with key as the agent does
func recoverRequest(clusterID, nonce string, key ed25519.PrivateKey) agentprotocol.RecoverRequest {
	sig := ed25519.Sign(key, agentprotocol.RecoverMessage(clusterID, nonce))
	return agentprotocol.RecoverRequest{ClusterID: clusterID, PublicKey: publicKey(key), Nonce: nonce, Signature: base64.StdEncoding.EncodeToString(sig)}
}

// client sends Run's requests, a new connection each time so each presents the certificate its given
type client struct {
	target Target
}

// identity is the client certificate an enrolled cluster presents, with its key
type identity struct {
	cert tls.Certificate
}

// sealed is a snapshot ready to send, its protobuf and the compressed body
type sealed struct {
	id       string
	raw, zst []byte
}

func (c *client) http(id *identity) *http.Client {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: c.target.RootCAs}
	if id != nil {
		cfg.Certificates = []tls.Certificate{id.cert}
	}
	return &http.Client{
		Timeout:       30 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true},
	}
}

// post sends body as JSON and gives back the status and the answer
func (c *client) post(t *testing.T, id *identity, path string, body any) (int, []byte) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	res, err := c.http(id).Post(c.target.URL+path, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatalf("POST %s: %s", path, redact.Scrub(err))
	}
	defer func() { _ = res.Body.Close() }()
	ans, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, ans
}

// send posts a snapshot with the protocol's headers, signed by key, and gives back the status
func (c *client) send(t *testing.T, id *identity, s sealed, contentType string, key ed25519.PrivateKey) int {
	t.Helper()
	code, err := c.do(id, s, contentType, key)
	if err != nil {
		t.Fatalf("POST %s: %s", agentprotocol.PathSnapshots, redact.Scrub(err))
	}
	return code
}

// sendNoCert posts a snapshot without a client certificate
func (c *client) sendNoCert(t *testing.T, s sealed) (int, error) {
	t.Helper()
	return c.do(nil, s, agentprotocol.ContentType, newKey(t))
}

func (c *client) do(id *identity, s sealed, contentType string, key ed25519.PrivateKey) (int, error) {
	req, err := http.NewRequest(http.MethodPost, c.target.URL+agentprotocol.PathSnapshots, bytes.NewReader(s.zst))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Content-Encoding", agentprotocol.ContentEncoding)
	req.Header.Set(agentprotocol.HeaderSnapshotID, s.id)
	req.Header.Set(agentprotocol.HeaderSignature, snapshot.Sign(key, s.raw).Signature)
	res, err := c.http(id).Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, nil
}

// newSnapshot seals a one-object snapshot, the acme/shop ConfigMap, under the chain, with a new id
func newSnapshot(t *testing.T, chain snapshot.Chain) sealed {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	return newSnapshotID(t, chain, id.String())
}

// newSnapshotID seals the snapshot under the id given, its capture time makes its bytes differ from any earlier one's
func newSnapshotID(t *testing.T, chain snapshot.Chain, id string) sealed {
	t.Helper()
	s := &snapshotv1alpha1.Snapshot{
		Id:         id,
		CapturedAt: timestamppb.Now(),
		Cluster:    &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer:   &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "conformance"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "shop-config",
			ManifestJson: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"shop-config","namespace":"shop"},"data":{"color":"blue"}}`}},
	}
	raw, err := snapshot.Seal(s, chain)
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	zst, err := snapshot.Compress(raw)
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	return sealed{id: s.Id, raw: raw, zst: zst}
}

func enrollRequest(token string, key ed25519.PrivateKey) agentprotocol.EnrollRequest {
	return agentprotocol.EnrollRequest{Token: token, PublicKey: publicKey(key), Fingerprint: "acme-shop-fingerprint", AgentVersion: "v0.5.0"}
}

func newKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(redact.Scrub(err))
	}
	return k
}

func publicKey(k ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))
}

// checkCert fails unless pemCert is one PEM client certificate for key, which is what the agent checks before saving it
func checkCert(t *testing.T, pemCert string, key ed25519.PrivateKey) {
	t.Helper()
	block, _ := pem.Decode([]byte(pemCert))
	if block == nil {
		t.Fatal("certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatalf("certificate: %s", redact.Scrub(err))
	}
	if pub, ok := leaf.PublicKey.(ed25519.PublicKey); !ok || !pub.Equal(key.Public()) {
		t.Fatal("certificate is not for the key sent")
	}
	if !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) {
		t.Fatal("certificate is not for client authentication")
	}
	if !time.Now().Before(leaf.NotAfter) {
		t.Fatal("certificate has expired already")
	}
}

func tlsCert(t *testing.T, pemCert string, key ed25519.PrivateKey) tls.Certificate {
	t.Helper()
	block, _ := pem.Decode([]byte(pemCert))
	if block == nil {
		t.Fatal("certificate is not PEM")
	}
	return tls.Certificate{Certificate: [][]byte{block.Bytes}, PrivateKey: key}
}

// want fails unless code is one of ok
func want(t *testing.T, code int, ok ...int) {
	t.Helper()
	if !slices.Contains(ok, code) {
		t.Fatalf("answered %d, want %v", code, ok)
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
