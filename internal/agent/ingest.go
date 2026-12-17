// sends snapshots to SetDrift ingest over mutual TLS, enrolling with a one-time token, renewing the certificate before it expires and rotating the key

package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// ContentType is the snapshot body's media type on the wire
const ContentType = "application/vnd.setdrift.snapshot.v1alpha2+protobuf"

// Ingest is the SetDrift ingest destination, protocol v1alpha1
type Ingest struct {
	// the base URL, like https://ingest.setdrift.io
	URL string
	// the CAs trusted for ingest's server certificate, nil means the system roots
	RootCAs *x509.CertPool
	// the file holding the one-time enrollment token, mounted from the chart's enrollment.tokenSecret
	TokenFile string
	// saves the state after enrollment, renewal and rotation
	Store Store
	// gives the cluster fingerprint for enrollment
	Fingerprint func(ctx context.Context) (string, error)
	// how old the signing key may get before its replaced, zero never rotates
	RotateAfter time.Duration
	// tells how many snapshots are buffered, rotation waits for none, so ingest never gets one signed by a retired key
	Buffered func() int
	Version  string
	Log      *slog.Logger
	Now      func() time.Time

	mu sync.Mutex
	// the client certificate with the agent's key, swapped on renewal
	cert *tls.Certificate
	// when the certificate's life started for renewal and when it expires
	// the start is when the agent received it, ingest may backdate NotBefore for clock skew, which would make half its life pass at once
	start, notAfter time.Time
	// set by a 403, so the next Prepare renews at once
	renewNow bool
}

// Ready tells if the agent is enrolled, a snapshot before then couldnt name its cluster
func (in *Ingest) Ready() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.cert != nil
}

// Name gives the ingest URL
func (in *Ingest) Name() string { return "ingest " + in.URL }

// Prepare enrolls when the state has no certificate, renews when less than half its life is left, and rotates the key when its due
func (in *Ingest) Prepare(ctx context.Context, st *State) error {
	if in.Now == nil {
		in.Now = time.Now
	}
	// checking if the agent was ever enrolled
	if len(st.Cert) == 0 || st.ClusterID == "" {
		return in.enroll(ctx, st)
	}
	// loading the certificate once, a later Prepare keeps the time it was received
	if !in.Ready() {
		if err := in.useCert(st, false); err != nil {
			return err
		}
	}
	now := in.Now()
	in.mu.Lock()
	half := in.start.Add(in.notAfter.Sub(in.start) / 2)
	force := in.renewNow
	in.mu.Unlock()
	// checking if the key is due for rotation and the buffer is empty, a new key comes with a renewal
	if in.RotateAfter > 0 && now.Sub(st.KeyCreated) > in.RotateAfter && (in.Buffered == nil || in.Buffered() == 0) {
		return in.rotate(ctx, st)
	}
	if force || now.After(half) {
		return in.renew(ctx, st, st.Key)
	}
	return nil
}

// enroll trades the one-time token for a certificate, cluster and org
func (in *Ingest) enroll(ctx context.Context, st *State) error {
	raw, err := os.ReadFile(in.TokenFile)
	if err != nil {
		return fmt.Errorf("enrollment: reading the token file (the chart's enrollment.tokenSecret): %w", err)
	}
	fp, err := in.Fingerprint(ctx)
	if err != nil {
		return err
	}
	req := map[string]string{
		"token":         strings.TrimSpace(string(raw)),
		"public_key":    publicKey(st.Key),
		"fingerprint":   fp,
		"agent_version": in.Version,
	}
	var resp struct {
		ClusterID   string `json:"cluster_id"`
		OrgID       string `json:"org_id"`
		Certificate string `json:"certificate"`
		CA          string `json:"ca"`
	}
	code, msg, err := in.post(ctx, in.client(false), "/v1/enroll", req, &resp)
	if err != nil {
		return fmt.Errorf("enrollment: %w", err)
	}
	if code == http.StatusUnauthorized {
		return errors.New("enrollment: ingest refused the token (bad, used or expired), make a new one and update the token Secret")
	}
	if code != http.StatusOK {
		return fmt.Errorf("enrollment: ingest answered %d: %s", code, msg)
	}
	st.Cert, st.CA, st.ClusterID, st.OrgID = []byte(resp.Certificate), []byte(resp.CA), resp.ClusterID, resp.OrgID
	if err := in.useCert(st, true); err != nil {
		return err
	}
	if err := in.Store.Save(ctx, st); err != nil {
		return err
	}
	in.Log.Info("enrolled", "cluster_id", st.ClusterID, "org_id", st.OrgID)
	return nil
}

// renew asks for a new certificate for key, the current key or a new one during rotation, over mutual TLS with the current certificate
func (in *Ingest) renew(ctx context.Context, st *State, key ed25519.PrivateKey) error {
	var resp struct {
		Certificate string `json:"certificate"`
	}
	code, msg, err := in.post(ctx, in.client(true), "/v1/renew", map[string]string{"public_key": publicKey(key)}, &resp)
	if err != nil {
		return fmt.Errorf("renewal: %w", err)
	}
	if code == http.StatusForbidden {
		return errors.New("renewal: ingest refused this cluster (revoked or unknown), it needs a new enrollment")
	}
	if code != http.StatusOK {
		return fmt.Errorf("renewal: ingest answered %d: %s", code, msg)
	}
	next := *st
	next.Key, next.Cert = key, []byte(resp.Certificate)
	if err := in.useCert(&next, true); err != nil {
		return err
	}
	if err := in.Store.Save(ctx, &next); err != nil {
		return err
	}
	*st = next
	in.mu.Lock()
	in.renewNow = false
	notAfter := in.notAfter
	in.mu.Unlock()
	in.Log.Info("certificate renewed", "expires", notAfter.UTC().Format(time.RFC3339))
	return nil
}

// rotate makes a new key and has ingest certify it, the old key is gone once the new certificate is saved
func (in *Ingest) rotate(ctx context.Context, st *State) error {
	key, err := NewKey()
	if err != nil {
		return err
	}
	created := in.Now()
	if err := in.renew(ctx, st, key); err != nil {
		return fmt.Errorf("key rotation: %w", err)
	}
	st.KeyCreated = created
	if err := in.Store.Save(ctx, st); err != nil {
		return err
	}
	in.Log.Info("signing key rotated")
	return nil
}

// useCert takes the state and makes its certificate the one the client presents, checking it certifies the agent's key
// fresh says it came from ingest just now, so its life is counted from now, one loaded from the Secret counts from NotBefore
func (in *Ingest) useCert(st *State, fresh bool) error {
	block, _ := pem.Decode(st.Cert)
	if block == nil {
		return errors.New("ingest's certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("ingest's certificate: %w", err)
	}
	pub, ok := leaf.PublicKey.(ed25519.PublicKey)
	if !ok || !pub.Equal(st.Key.Public()) {
		return errors.New("ingest's certificate is not for the agent's key")
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.cert = &tls.Certificate{Certificate: [][]byte{block.Bytes}, PrivateKey: st.Key, Leaf: leaf}
	in.start, in.notAfter = leaf.NotBefore, leaf.NotAfter
	if now := in.Now(); fresh && now.After(in.start) {
		in.start = now
	}
	return nil
}

// Send posts one snapshot and turns ingest's answer into an outcome
func (in *Ingest) Send(ctx context.Context, e Entry) (Outcome, error) {
	if !in.Ready() {
		return Retry, errors.New("not enrolled yet")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, in.URL+"/v1/snapshots", bytes.NewReader(e.Body))
	if err != nil {
		return Retry, err
	}
	req.Header.Set("Content-Type", ContentType)
	req.Header.Set("Content-Encoding", "zstd")
	req.Header.Set("X-SetDrift-Snapshot-Id", e.ID)
	req.Header.Set("X-SetDrift-Signature", e.Signature.Signature)
	res, err := in.client(true).Do(req)
	if err != nil {
		return Retry, err
	}
	defer func() { _ = res.Body.Close() }()
	msg := message(res.Body)
	switch res.StatusCode {
	case http.StatusCreated, http.StatusOK:
		return Delivered, nil
	case http.StatusAccepted:
		return Delivered, fmt.Errorf("ingest accepted it for review (quarantined): %s", msg)
	case http.StatusConflict:
		return Retry, fmt.Errorf("ingest reads an older snapshot schema than this agent writes, snapshots stay buffered until ingest is upgraded: %s", msg)
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return Drop, fmt.Errorf("ingest refused it (%d): %s", res.StatusCode, msg)
	case http.StatusForbidden:
		in.mu.Lock()
		in.renewNow = true
		in.mu.Unlock()
		return Retry, fmt.Errorf("ingest refused this agent's identity (403): %s", msg)
	}
	return Retry, fmt.Errorf("ingest answered %d: %s", res.StatusCode, msg)
}

// ReportHealth posts the agent's health
func (in *Ingest) ReportHealth(ctx context.Context, h Health) error {
	if !in.Ready() {
		return nil
	}
	code, msg, err := in.post(ctx, in.client(true), "/v1/health", h, nil)
	if err != nil {
		return err
	}
	if code != http.StatusNoContent && code != http.StatusOK {
		return fmt.Errorf("ingest answered %d: %s", code, msg)
	}
	return nil
}

// client gives back an HTTPS client on TLS 1.3, presenting the agent's certificate when mutual is set
func (in *Ingest) client(mutual bool) *http.Client {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: in.RootCAs}
	if mutual {
		cfg.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			in.mu.Lock()
			defer in.mu.Unlock()
			if in.cert == nil {
				return &tls.Certificate{}, nil
			}
			return in.cert, nil
		}
	}
	return &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, Proxy: http.ProxyFromEnvironment}}
}

// post sends body as JSON and decodes a 200 answer into out, giving back the status and the answer's message
func (in *Ingest) post(ctx context.Context, c *http.Client, path string, body, out any) (int, string, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, in.URL+path, bytes.NewReader(b))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusOK && out != nil {
		return res.StatusCode, "", json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out)
	}
	return res.StatusCode, message(res.Body), nil
}

// message reads the start of an answer for a log line
func message(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, 512))
	return strings.TrimSpace(string(b))
}

// publicKey gives back the base64 of a key's raw 32-byte public key, the form enroll and renew take
func publicKey(k ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
