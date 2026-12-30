// sends snapshots to SetDrift ingest over mutual TLS, enrolling with a one-time token, renewing the certificate before it expires and rotating the key

package uplink

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/deadline"
	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
)

// ContentType is the snapshot body's media type on the wire
const ContentType = agentprotocol.ContentType

// Ingest is the SetDrift ingest destination, protocol v1alpha1
type Ingest struct {
	// the base URL, like https://ingest.example.com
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
	// tells if a text holds a credential, an error's text that does is left out of logs
	// the collector gives its redactor's check and the gatekeeper its own detector's, so neither links the other's, nil leaves every answer out
	HasCredential func(string) bool
	Version       string
	Log           *slog.Logger
	Now           func() time.Time

	mu sync.Mutex
	// one client for enrollment and one for mutual TLS, each with one transport reused for every request
	plain, mutual *http.Client
	// the client certificate with the agent's key, swapped on renewal
	cert *tls.Certificate
	// when the certificate's life started for renewal and when it expires
	// the start is when the agent received it, ingest may backdate NotBefore for clock skew, which would make half its life pass at once
	start, notAfter time.Time
	// set by a 401 or 403 to any request, so the next Prepare renews at once
	renewNow bool
	// set when renewal is refused, revoked or unknown, so the next Prepare enrolls again with the token file
	refused bool
	// set by a 429 or 503 with Retry-After, by path, nothing is sent there before then, another path's limit doesnt hold it
	held map[string]time.Time
	// a state ingest answered with that couldnt be saved yet, its saved and put to use at the next Prepare
	// the token is burned and the certificate issued once ingest answers, so the answer is kept rather than asked for again
	unsaved *State
	// the SHA-256 of a token ingest took but answered with something unusable, ingest burns a token on any 200, so its never sent again
	spent string
	// the last reported values ingest gave, reported.go
	reported reportedCache
}

// errRecoveryRefused says ingest refused recovery with the agent's key (401), or doesnt offer it (404), so only a token can enroll the agent again
var errRecoveryRefused = errors.New("ingest refused recovery with the agent's key")

// ErrSpentToken says the token in the token file was used up by an enrollment whose answer couldnt be used
var ErrSpentToken = errors.New("enrollment: ingest took the token but its answer could not be used, so the token is spent; put a new token in the token Secret")

// the timeouts of ingest's transport, a whole request is bounded by its context instead, so a large snapshot on a slow link can finish
const (
	dialTimeout           = 10 * time.Second
	responseHeaderTimeout = 60 * time.Second
	idleConnTimeout       = 90 * time.Second
	// postTimeout bounds enrollment, renewal, recovery and health, which are small
	postTimeout = 60 * time.Second
)

// Ready tells if the agent is enrolled, a snapshot before then couldnt name its cluster
func (in *Ingest) Ready() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.cert != nil
}

// clock gives the time by Now, or the wall clock before Prepare sets it
func (in *Ingest) clock() time.Time {
	if in.Now == nil {
		return time.Now()
	}
	return in.Now()
}

// Name gives the ingest URL
func (in *Ingest) Name() string { return "ingest " + in.URL }

// Prepare enrolls when the state has no certificate, renews when less than half its life is left, and rotates the key when its due
// with an expired certificate it recovers with its key, and when ingest refuses that, or refused the certificate, it enrolls again with the token file, keeping the key and the chain
func (in *Ingest) Prepare(ctx context.Context, st *State) error {
	if in.Now == nil {
		in.Now = time.Now
	}
	// checking if an earlier answer is still to be saved, if so thats done first
	in.mu.Lock()
	unsaved := in.unsaved
	in.mu.Unlock()
	if unsaved != nil {
		if err := in.saveAndUse(ctx, st, unsaved); err != nil {
			return err
		}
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
	force, refused, expired := in.renewNow, in.refused, !now.Before(in.notAfter)
	in.mu.Unlock()
	// checking if the certificate can no longer renew, if so the agent recovers with its key, or a new token in the token Secret enrolls it again
	if expired || refused {
		why := "the client certificate expired and ingest refused recovery with the agent's key"
		// a refused certificate means the cluster is revoked or unknown, which recovery would be refused for too
		if !refused {
			err := in.recover(ctx, st)
			if err == nil {
				return nil
			}
			if !errors.Is(err, errRecoveryRefused) {
				return fmt.Errorf("the client certificate expired, so the agent is recovering with its key: %w", err)
			}
		}
		if refused {
			why = "ingest refused this cluster's certificate (revoked or unknown)"
		}
		if err := in.enroll(ctx, st); err != nil {
			return fmt.Errorf("%s, so the agent is enrolling again with the token file: %w", why, err)
		}
		return nil
	}
	renewDue := force || now.After(half)
	// checking if the key is due for rotation and the buffer is empty, a new key comes with a renewal
	if in.RotateAfter > 0 && now.Sub(st.KeyCreated) > in.RotateAfter && (in.Buffered == nil || in.Buffered() == 0) {
		err := in.rotate(ctx, st)
		// checking if rotation failed while a renewal is due, if so the current key is renewed so the certificate never lapses
		if err != nil && renewDue {
			if rerr := in.renew(ctx, st, st.Key); rerr != nil {
				return errors.Join(err, rerr)
			}
			return fmt.Errorf("%w (the current key was renewed instead)", err)
		}
		return err
	}
	if renewDue {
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
	token := strings.TrimSpace(string(raw))
	sum := sha256.Sum256([]byte(token))
	tokenHash := hex.EncodeToString(sum[:])
	// checking if this token was already spent, if so ingest would only answer 401, so nothing is sent until a new token is there
	in.mu.Lock()
	spent := in.spent == tokenHash
	in.mu.Unlock()
	if spent {
		return ErrSpentToken
	}
	req := agentprotocol.EnrollRequest{Token: token, PublicKey: publicKey(st.Key), Fingerprint: fp, AgentVersion: in.Version}
	var resp agentprotocol.Enrolled
	// the answer's text is never kept, ingest or a proxy in front of it could quote the token back
	code, wait, err := in.post(ctx, in.client(false), agentprotocol.PathEnroll, req, &resp)
	// a 200 whose body cant be read still burned the token, the reason is the transport's or the deadline's when reading failed, never the decoder's
	if err != nil && code == http.StatusOK {
		var read *readError
		if errors.As(err, &read) {
			return in.spend(tokenHash, "its answer couldn't be read: "+errclass.Replace(err, errclass.Network))
		}
		return in.spend(tokenHash, "its answer is not the enrollment JSON, something other than ingest may be answering, check --ingest-url")
	}
	if err != nil {
		return fmt.Errorf("enrollment: %w", err)
	}
	if code == http.StatusUnauthorized {
		return errors.New("enrollment: ingest refused the token (bad, used or expired), make a new one and update the token Secret")
	}
	if code != http.StatusOK {
		return in.busy("enrollment", code, wait)
	}
	next := *st
	next.Cert, next.CA, next.ClusterID, next.OrgID = []byte(resp.Certificate), []byte(resp.CA), resp.ClusterID, resp.OrgID
	// checking the answer is usable before anything is saved, a bad one spent the token all the same
	if resp.ClusterID == "" {
		return in.spend(tokenHash, "its answer has no cluster_id")
	}
	// the ids are logged, so ones that aren't plain ids, or hold the token, are never taken
	if !plainID(resp.ClusterID) || resp.OrgID != "" && !plainID(resp.OrgID) || strings.Contains(resp.ClusterID+" "+resp.OrgID, token) {
		return in.spend(tokenHash, "its answer's cluster_id or org_id isn't an id")
	}
	if _, err := parseCert(&next); err != nil {
		return in.spend(tokenHash, errclass.Replace(err, errclass.Network))
	}
	// saving before the certificate goes live, so a failed save is retried at the next check rather than lost on a restart
	if err := in.saveAndUse(ctx, st, &next); err != nil {
		return err
	}
	in.Log.Info("enrolled", "cluster_id", st.ClusterID, "org_id", st.OrgID)
	return nil
}

// plainID tells if s is at most 64 letters, digits, dots, dashes and underscores, as an id is
func plainID(s string) bool {
	return s != "" && len(s) <= 64 && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-") == ""
}

// spend records the token as spent, so its never sent again, and gives back the error saying a new one is needed
func (in *Ingest) spend(tokenHash, why string) error {
	in.mu.Lock()
	in.spent = tokenHash
	in.mu.Unlock()
	return fmt.Errorf("%w (%s)", ErrSpentToken, why)
}

// saveAndUse checks next's certificate is for its key, saves next, then makes it the live state and certificate
// the certificate goes live only once saved, so a crash or failed save never leaves one in use that the Secret doesnt hold
func (in *Ingest) saveAndUse(ctx context.Context, st, next *State) error {
	cert, err := parseCert(next)
	if err != nil {
		return err
	}
	if err := in.Store.Save(ctx, next); err != nil {
		in.mu.Lock()
		in.unsaved = next
		in.mu.Unlock()
		return fmt.Errorf("saving the new certificate (tried again at the next check): %w", err)
	}
	in.mu.Lock()
	in.unsaved = nil
	in.mu.Unlock()
	*st = *next
	in.install(cert, true)
	return nil
}

// renew asks for a new certificate for key, the current key or a new one during rotation, over mutual TLS with the current certificate
func (in *Ingest) renew(ctx context.Context, st *State, key ed25519.PrivateKey) error {
	var resp agentprotocol.Renewed
	code, wait, err := in.post(ctx, in.client(true), agentprotocol.PathRenew, agentprotocol.RenewRequest{PublicKey: publicKey(key)}, &resp)
	if err != nil {
		return notJSON("renewal", code, fmt.Errorf("renewal: %w", err))
	}
	if code == http.StatusForbidden {
		in.mu.Lock()
		in.refused = true
		in.mu.Unlock()
		return errors.New("renewal: ingest refused this cluster (revoked or unknown), put a new enrollment token in the token Secret and the agent enrolls again with it")
	}
	if code != http.StatusOK {
		return in.busy("renewal", code, wait)
	}
	next := *st
	next.Key, next.Cert = key, []byte(resp.Certificate)
	// a certificate for a pending key ends the rotation, the pending key becomes the key
	if st.PendingKey != nil && key.Equal(st.PendingKey) {
		next.PendingKey, next.KeyCreated = nil, in.Now()
	}
	if err := in.saveAndUse(ctx, st, &next); err != nil {
		return err
	}
	in.mu.Lock()
	notAfter := in.notAfter
	in.mu.Unlock()
	in.Log.Info("certificate renewed", "expires", notAfter.UTC().Format(time.RFC3339))
	return nil
}

// recover trades a signed challenge for a new certificate, for an enrolled agent whose certificate expired, so it needs no new token
// the pending key is tried too, ingest may have certified it in a rotation whose answer the agent never saved
func (in *Ingest) recover(ctx context.Context, st *State) error {
	keys := []ed25519.PrivateKey{st.Key}
	if st.PendingKey != nil && !st.PendingKey.Equal(st.Key) {
		keys = append(keys, st.PendingKey)
	}
	var err error
	for _, key := range keys {
		if err = in.recoverWith(ctx, st, key); !errors.Is(err, errRecoveryRefused) {
			return err
		}
	}
	return err
}

// recoverWith asks ingest for a nonce, signs it with key and gives the answer's certificate the same checks as enrollment's
func (in *Ingest) recoverWith(ctx context.Context, st *State, key ed25519.PrivateKey) error {
	var ch agentprotocol.RecoverChallenge
	code, wait, err := in.post(ctx, in.client(false), agentprotocol.PathRecoverChallenge, agentprotocol.RecoverChallengeRequest{ClusterID: st.ClusterID}, &ch)
	if err := in.recoverAnswer(code, wait, err); err != nil {
		return err
	}
	if ch.Nonce == "" {
		return errors.New("recovery: ingest's challenge has no nonce")
	}
	req := agentprotocol.RecoverRequest{ClusterID: st.ClusterID, PublicKey: publicKey(key), Nonce: ch.Nonce,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, agentprotocol.RecoverMessage(st.ClusterID, ch.Nonce)))}
	var resp agentprotocol.Enrolled
	code, wait, err = in.post(ctx, in.client(false), agentprotocol.PathRecover, req, &resp)
	if err := in.recoverAnswer(code, wait, err); err != nil {
		return err
	}
	// the agent comes back as the same cluster and org, or its chain would continue under another
	if resp.ClusterID != st.ClusterID || resp.OrgID != st.OrgID {
		return errors.New("recovery: ingest answered for another cluster or org")
	}
	next := *st
	next.Key, next.Cert, next.CA = key, []byte(resp.Certificate), []byte(resp.CA)
	if st.PendingKey != nil && key.Equal(st.PendingKey) {
		next.PendingKey, next.KeyCreated = nil, in.Now()
	}
	if err := in.saveAndUse(ctx, st, &next); err != nil {
		return err
	}
	in.Log.Info("recovered with the agent's key", "cluster_id", st.ClusterID)
	return nil
}

// recoverAnswer turns a recovery step's answer into nil for 200, errRecoveryRefused for 401 or 404, or an error to try again at the next check
func (in *Ingest) recoverAnswer(code int, wait time.Duration, err error) error {
	switch {
	case err != nil:
		return notJSON("recovery", code, fmt.Errorf("recovery: %w", err))
	case code == http.StatusOK:
		return nil
	case code == http.StatusUnauthorized || code == http.StatusNotFound:
		return fmt.Errorf("%w (%d)", errRecoveryRefused, code)
	}
	return in.busy("recovery", code, wait)
}

// busy gives the error for an answer the agent tries again, carrying how long ingest asked it to wait
func (in *Ingest) busy(step string, code int, wait time.Duration) error {
	if wait <= 0 {
		return fmt.Errorf("%s: ingest answered %d", step, code)
	}
	until := in.clock().Add(wait)
	return &waitError{err: fmt.Errorf("%s: ingest answered %d and asked the agent to wait until %s", step, code, until.UTC().Format(time.RFC3339)), wait: wait}
}

// rotate has ingest certify a new key, saved as pending before ingest sees it, so a crash or failed save never loses a key ingest certified
// a pending key left by an earlier try is used again
func (in *Ingest) rotate(ctx context.Context, st *State) error {
	if st.PendingKey == nil {
		key, err := NewKey()
		if err != nil {
			return err
		}
		next := *st
		next.PendingKey = key
		if err := in.Store.Save(ctx, &next); err != nil {
			return fmt.Errorf("key rotation: saving the new key: %w", err)
		}
		*st = next
	}
	if err := in.renew(ctx, st, st.PendingKey); err != nil {
		return fmt.Errorf("key rotation: %w", err)
	}
	in.Log.Info("signing key rotated")
	return nil
}

// parseCert takes the state and gives back its certificate as the client presents it, checking it certifies the state's key
func parseCert(st *State) (*tls.Certificate, error) {
	block, _ := pem.Decode(st.Cert)
	if block == nil {
		return nil, errors.New("ingest's certificate is not PEM")
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		// x509's error quotes parts of the certificate
		return nil, errors.New("ingest's certificate can't be parsed")
	}
	pub, ok := leaf.PublicKey.(ed25519.PublicKey)
	if !ok || !pub.Equal(st.Key.Public()) {
		return nil, errors.New("ingest's certificate is not for the agent's key")
	}
	return &tls.Certificate{Certificate: [][]byte{block.Bytes}, PrivateKey: st.Key, Leaf: leaf}, nil
}

// useCert takes the state and makes its certificate the one the client presents, for one loaded from the Secret, whose life counts from NotBefore
func (in *Ingest) useCert(st *State, fresh bool) error {
	cert, err := parseCert(st)
	if err != nil {
		return err
	}
	in.install(cert, fresh)
	return nil
}

// install makes cert the one the client presents and closes idle connections, so the next request presents it
// fresh says it came from ingest just now, so its life is counted from now
func (in *Ingest) install(cert *tls.Certificate, fresh bool) {
	in.mu.Lock()
	in.cert = cert
	in.start, in.notAfter = cert.Leaf.NotBefore, cert.Leaf.NotAfter
	if now := in.Now(); fresh && now.After(in.start) {
		in.start = now
	}
	// a certificate ingest just gave answers any refusal before it
	if fresh {
		in.refused, in.renewNow = false, false
	}
	mutual := in.mutual
	in.mu.Unlock()
	if mutual != nil {
		mutual.CloseIdleConnections()
	}
}

// Send posts one snapshot and turns ingest's answer into an outcome
func (in *Ingest) Send(ctx context.Context, e Entry) (Outcome, error) {
	if !in.Ready() {
		return Retry, errors.New("not enrolled yet")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, in.URL+agentprotocol.PathSnapshots, bytes.NewReader(e.Body))
	if err != nil {
		return Retry, err
	}
	req.Header.Set("Content-Type", ContentType)
	req.Header.Set("Content-Encoding", agentprotocol.ContentEncoding)
	req.Header.Set(agentprotocol.HeaderSnapshotID, e.ID)
	req.Header.Set(agentprotocol.HeaderSignature, e.Signature.Signature)
	res, err := in.do(in.client(true), req)
	if err != nil {
		return Retry, ended(err, ctx)
	}
	defer func() { _ = res.Body.Close() }()
	drain(res.Body)
	// a redirect is never followed, so a proxy's login page cant count as delivered and nothing leaves TLS
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return Retry, fmt.Errorf("ingest answered with a redirect (%d), which the agent never follows, check --ingest-url", res.StatusCode)
	}
	switch res.StatusCode {
	case http.StatusCreated, http.StatusOK:
		return Delivered, nil
	case http.StatusAccepted:
		return Delivered, errors.New("ingest accepted it for review (quarantined)")
	case http.StatusConflict:
		return Retry, errors.New("ingest reads an older snapshot schema than this agent writes, snapshots stay buffered until ingest is upgraded")
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return Drop, fmt.Errorf("ingest refused it (%d): %s", res.StatusCode, http.StatusText(res.StatusCode))
	case http.StatusUnauthorized, http.StatusForbidden:
		return Retry, fmt.Errorf("ingest refused this agent's identity (%d)", res.StatusCode)
	}
	err = fmt.Errorf("ingest answered %d: %s", res.StatusCode, http.StatusText(res.StatusCode))
	// a 429 or 503 may say how long to wait, the agent waits at least that long
	return Retry, WithRetryAfter(err, res, in.clock())
}

// ReportHealth posts the agent's health and gives back what ingest asked for in its answer
// a 204, or a 200 with an empty or blank body, asks for nothing
// ingest's 200 always has a JSON body, so one that isnt JSON came from something else, likely a proxy, and is an error that never quotes the body
// an error reading the body, a dropped connection or the request's deadline, comes back as post gives it, a readError in SetDrift's words
func (in *Ingest) ReportHealth(ctx context.Context, h agentprotocol.Health) (agentprotocol.HealthReply, error) {
	var reply agentprotocol.HealthReply
	if !in.Ready() {
		return reply, nil
	}
	code, wait, err := in.post(ctx, in.client(true), agentprotocol.PathHealth, h, &reply)
	// checking if its a 200 whose body didnt decode, post gives io.EOF for an empty or blank one and errNotJSON for any other
	if err != nil && code == http.StatusOK {
		var read *readError
		switch {
		// checking if the body couldnt be read, if so its that error, a cut-off connection gives io.ErrUnexpectedEOF like a JSON body cut short does
		case errors.As(err, &read):
			return agentprotocol.HealthReply{}, err
		case errors.Is(err, io.EOF):
			return agentprotocol.HealthReply{}, nil
		case errors.Is(err, errNotJSON):
			return agentprotocol.HealthReply{}, errors.New("ingest answered the health report 200 with a body that isn't JSON, something other than ingest may be answering, check --ingest-url")
		}
	}
	if err != nil {
		return agentprotocol.HealthReply{}, err
	}
	if code != http.StatusNoContent && code != http.StatusOK {
		err = fmt.Errorf("ingest answered %d: %s", code, http.StatusText(code))
		// carrying the wait, so the caller holds off as long as ingest asked
		if wait > 0 {
			err = &waitError{err: err, wait: wait}
		}
		return agentprotocol.HealthReply{}, err
	}
	return reply, nil
}

// client gives back the HTTPS client on TLS 1.3, presenting the agent's certificate when mutual is set
// each is made once and reused, so connections are kept and closed when idle rather than left open by a transport per request
func (in *Ingest) client(mutual bool) *http.Client {
	in.mu.Lock()
	defer in.mu.Unlock()
	c := &in.plain
	if mutual {
		c = &in.mutual
	}
	if *c == nil {
		*c = in.newClient(mutual)
	}
	return *c
}

// newClient builds one of ingest's clients, it follows no redirect and has no overall timeout, each request has its context's
func (in *Ingest) newClient(mutual bool) *http.Client {
	scrubLog()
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
	return &http.Client{
		// a redirect comes back as the answer, so the token or a snapshot never goes to another address and a 3xx is never taken for delivered
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: cfg, Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true,
			DialContext:         (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			TLSHandshakeTimeout: dialTimeout, ResponseHeaderTimeout: responseHeaderTimeout,
			IdleConnTimeout: idleConnTimeout, MaxIdleConnsPerHost: 2, OnProxyConnectResponse: proxyAnswer},
	}
}

// proxyAnswer gives a fixed error for a proxy's CONNECT answer that isnt 200
// net/http would give back the proxy's reason phrase as the whole error, and a proxy can put anything there
func proxyAnswer(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
	if res.StatusCode == http.StatusOK {
		return nil
	}
	return proxyStatus(res.StatusCode)
}

// do sends one request to ingest, every request goes through it, so an answer's status does the same whatever was asked
// a 401 or 403 has the next Prepare renew the certificate, and the Retry-After of a 429 or 503 holds that path until its over
func (in *Ingest) do(c *http.Client, req *http.Request) (*http.Response, error) {
	path := req.URL.Path
	now := in.clock()
	in.mu.Lock()
	until := in.held[path]
	in.mu.Unlock()
	// checking if ingest asked for a pause here, if so nothing is sent until its over
	if now.Before(until) {
		return nil, &waitError{err: fmt.Errorf("ingest asked the agent to wait, trying again after %s", until.UTC().Format(time.RFC3339)), wait: until.Sub(now)}
	}
	res, err := c.Do(req)
	if err != nil {
		// every request's transport error is rewritten here, so none keeps a byte the server or a proxy sent
		return nil, ServerError(err)
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden {
		in.renewNow = true
	}
	if wait := retryAfter(res, now); wait > 0 {
		if in.held == nil {
			in.held = map[string]time.Time{}
		}
		in.held[path] = now.Add(asked(wait))
	}
	return res, nil
}

// errNotJSON is a 200 body that didnt decode, in place of the decoder's error, which quotes a character or a number of the body
var errNotJSON = errors.New("the answer isn't the expected JSON")

// post sends body as JSON and decodes a 200 answer into out, giving back the status and any Retry-After
func (in *Ingest) post(ctx context.Context, c *http.Client, path string, body, out any) (int, time.Duration, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return 0, 0, err
	}
	rctx, cancel := context.WithTimeout(ctx, postTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(rctx, http.MethodPost, in.URL+path, bytes.NewReader(b))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := in.do(c, req)
	if err != nil {
		return 0, 0, ended(err, ctx, rctx)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusOK && out != nil {
		body := &recordReader{r: res.Body}
		err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(out)
		if err == nil {
			return res.StatusCode, 0, nil
		}
		// checking if the caller's or the request's context ended, if so thats the reason whatever error surfaced first, the transport's or the decoder's
		// invoking deadline.Err, which also sees a parent canceled before its child and a deadline passed before its timer, its defined in internal/deadline/deadline.go
		if cause := deadline.Err(ctx, rctx); cause != nil {
			return res.StatusCode, 0, &readError{cause}
		}
		// checking if reading the body failed, if so thats the error, not what the decoder made of the bytes it got
		if body.err != nil {
			return res.StatusCode, 0, &readError{ServerError(body.err)}
		}
		// an empty or blank body is the one failure a caller tells apart
		if errors.Is(err, io.EOF) {
			return res.StatusCode, 0, io.EOF
		}
		return res.StatusCode, 0, errNotJSON
	}
	drain(res.Body)
	return res.StatusCode, retryAfter(res, in.clock()), nil
}

// ended takes a request's error, do's, and its contexts and gives it back with the deadline or cancel in front when a context ended, so errors.Is finds it whatever the transport made of it
func ended(err error, ctxs ...context.Context) error {
	cause := deadline.Err(ctxs...)
	if cause == nil || errors.Is(err, cause) {
		return err
	}
	return fmt.Errorf("%w: %w", cause, err)
}

// recordReader reads r and keeps its first error other than io.EOF, the transport's, never the decoder's
type recordReader struct {
	r   io.Reader
	err error
}

func (b *recordReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && err != io.EOF && b.err == nil {
		b.err = err
	}
	return n, err
}

// readError is an answer's body that couldnt be read, a dropped connection or the request's deadline, its text is the deadline's or ServerError's
type readError struct{ err error }

func (e *readError) Error() string { return e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

// notJSON gives back post's error for call, with a 200 that didnt decode made a plain error, the decoder's own quote a character or a value of the body
// a readError, the transport's or the deadline's, and any error before an answer come back as they are
func notJSON(call string, code int, err error) error {
	var read *readError
	if err == nil || code != http.StatusOK || errors.As(err, &read) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("ingest answered the %s 200 with a body that isn't the expected JSON, something other than ingest may be answering, check --ingest-url", call)
}

// drain reads off the start of an answer no one looks at, so the connection can be used again
func drain(r io.Reader) {
	_, _ = io.Copy(io.Discard, io.LimitReader(r, 4096))
}

// publicKey gives back the base64 of a key's raw 32-byte public key, the form enroll and renew take
func publicKey(k ed25519.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(k.Public().(ed25519.PublicKey))
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
