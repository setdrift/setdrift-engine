// tests the ingest destination against a fake ingest, enrollment, mutual TLS sends, renewal, key rotation and each answer ingest can give

package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// newIngestAgent takes a fake ingest and a token and gives back an agent sending to it, reading acme/shop manifests
func newIngestAgent(t *testing.T, fake *agentconformance.Ingest, token string) (*Agent, *Ingest) {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	store := &MemoryStore{}
	buf := &Buffer{Dir: t.TempDir(), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	in := &Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: store, Version: "v0.5.0-test", Log: log,
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil },
		Buffered:    func() int { n, _, _ := buf.Stats(); return n }}
	a, _ := newTestAgent(t, in)
	a.Store, a.Buffer = store, buf
	if err := a.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, in
}

// check enrollment, a signed send with the protocol's headers, health, renewal past half the certificate's life, and key rotation
func TestIngestEnrollSendRenewRotate(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	if !in.Ready() || fake.Enrolls != 1 {
		t.Fatalf("not enrolled: ready %v, enrolls %d, last error %q", in.Ready(), fake.Enrolls, a.Health().LastError)
	}
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	a.reportHealth(ctx)
	fake.Mu.Lock()
	if len(fake.Snapshots) != 1 || len(fake.Health) != 1 {
		t.Fatalf("ingest got %d snapshots, %d health reports", len(fake.Snapshots), len(fake.Health))
	}
	got := fake.Snapshots[0]
	if got.ContentType != ContentType || got.Encoding != "zstd" {
		t.Fatalf("headers %+v", got)
	}
	s, err := snapshot.Unmarshal(got.Body)
	if err != nil {
		t.Fatal(err)
	}
	if s.GetId() != got.ID || s.GetClusterId() != "cl-acme" || s.GetOrgId() != "org-acme" || s.GetSequence() != 1 {
		t.Fatalf("snapshot id %s header %s cluster %s org %s seq %d", s.GetId(), got.ID, s.GetClusterId(), s.GetOrgId(), s.GetSequence())
	}
	if n, ok := fake.Health[0]["buffer_snapshots"].(float64); !ok || n != 0 {
		t.Fatalf("health %v", fake.Health[0])
	}
	fake.Mu.Unlock()

	// before half the certificate's life nothing happens, after it a renewal
	in.Now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	if err := in.Prepare(ctx, a.state); err != nil || fake.Renewals != 0 {
		t.Fatalf("renewed early: %v, %d", err, fake.Renewals)
	}
	in.Now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	if err := in.Prepare(ctx, a.state); err != nil || fake.Renewals != 1 {
		t.Fatalf("renewal: %v, %d", err, fake.Renewals)
	}

	// a key older than RotateAfter is replaced, and the next snapshot is signed by the new one, which ingest checks against the new certificate
	old := a.state.Key
	in.RotateAfter = 40 * time.Minute
	in.Now = func() time.Time { return time.Now().Add(45 * time.Minute) }
	if err := in.Prepare(ctx, a.state); err != nil {
		t.Fatal(err)
	}
	if a.state.Key.Equal(old) || fake.Renewals != 2 || a.state.PendingKey != nil {
		t.Fatalf("key not rotated: renewals %d", fake.Renewals)
	}
	saved, _ := a.Store.Load(ctx, time.Now())
	if !saved.Key.Equal(a.state.Key) {
		t.Fatal("the rotated key was not saved")
	}
	in.Now = time.Now
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if len(fake.Snapshots) != 2 {
		t.Fatalf("after rotation ingest has %d snapshots, last error %q", len(fake.Snapshots), a.lastErr)
	}
	s2, _ := snapshot.Unmarshal(fake.Snapshots[1].Body)
	if s2.GetSequence() != 2 || s2.GetPreviousSnapshotSha256() != snapshot.SHA256(got.Body) {
		t.Fatalf("chain broken across rotation: seq %d", s2.GetSequence())
	}
}

// check that a short certificate backdated by the CA, 6 minutes with NotBefore 5 minutes back, renews after half its real life and not at every check
func TestIngestRenewsBackdatedCertAtHalfLife(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", 6*time.Minute)
	a, in := newIngestAgent(t, fake, "acme-token")
	start := time.Now()
	for _, c := range []struct {
		after    time.Duration
		renewals int
	}{{time.Minute, 0}, {2 * time.Minute, 0}, {3*time.Minute + 30*time.Second, 1}} {
		in.Now = func() time.Time { return start.Add(c.after) }
		if err := in.Prepare(ctx, a.state); err != nil {
			t.Fatal(err)
		}
		if fake.Renewals != c.renewals {
			t.Fatalf("after %v: %d renewals, want %d", c.after, fake.Renewals, c.renewals)
		}
	}
}

// check each answer ingest can give, 409 keeps buffering, 202 counts as delivered, 400 drops, 403 asks for a renewal
func TestIngestAnswers(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	a.Snapshot(ctx, true)
	e, _, _ := a.Buffer.Oldest()
	for _, c := range []struct {
		status int
		want   Outcome
	}{{http.StatusConflict, Retry}, {http.StatusAccepted, Delivered}, {http.StatusBadRequest, Drop}, {http.StatusRequestEntityTooLarge, Drop},
		{http.StatusForbidden, Retry}, {http.StatusServiceUnavailable, Retry}, {http.StatusOK, Delivered}} {
		fake.Mu.Lock()
		fake.Status = c.status
		fake.Mu.Unlock()
		if got, _ := in.Send(ctx, e); got != c.want {
			t.Errorf("%d: outcome %v, want %v", c.status, got, c.want)
		}
	}
	if !in.renewNow {
		t.Error("a 403 did not ask for a renewal")
	}
}

// check that a refused token leaves the agent waiting, taking no snapshot that couldnt name its cluster
func TestIngestBadToken(t *testing.T) {
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "not-the-token")
	if in.Ready() || a.Health().LastError == "" {
		t.Fatalf("ready %v with a bad token", in.Ready())
	}
	a.Snapshot(context.Background(), true)
	if n, _, _ := a.Buffer.Stats(); n != 0 {
		t.Fatal("a snapshot was taken before enrollment")
	}
}

// check that a redirect is never followed, for enrollment or a snapshot, so nothing goes to the other address and a 302 isnt taken for delivered
func TestIngestNoRedirects(t *testing.T) {
	ctx := context.Background()
	hits := 0
	var mu sync.Mutex
	elsewhere := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
	}))
	defer elsewhere.Close()
	// enrollment redirected to plain HTTP
	fake := agentconformance.New(t, "acme-token", time.Hour)
	fake.Redirect, fake.RedirectCode = elsewhere.URL, http.StatusTemporaryRedirect
	_, in := newIngestAgent(t, fake, "acme-token")
	if in.Ready() {
		t.Fatal("enrolled through a redirect")
	}
	// snapshots redirected, 302 as a login proxy would and 307 to plain HTTP
	fake2 := agentconformance.New(t, "acme-token", time.Hour)
	a2, in2 := newIngestAgent(t, fake2, "acme-token")
	a2.Snapshot(ctx, true)
	e, _, _ := a2.Buffer.Oldest()
	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		fake2.Mu.Lock()
		fake2.Redirect, fake2.RedirectCode = elsewhere.URL, code
		fake2.Mu.Unlock()
		if out, err := in2.Send(ctx, e); out != Retry || err == nil {
			t.Errorf("%d: outcome %v, want a retry", code, out)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if hits != 0 {
		t.Fatalf("the other address got %d requests", hits)
	}
}

// check that with an expired certificate an ingest without recovery doesnt offer, or one ingest refused, a new token in the token file enrolls the agent again, keeping its key and chain
func TestIngestReenrolls(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	key, seq := a.state.Key, a.state.Sequence
	// the certificate expires at an ingest from before recovery, the admin puts a new token in the token Secret
	fake.Mu.Lock()
	fake.Token, fake.NoRecover = "acme-token-2", true
	fake.Mu.Unlock()
	if err := os.WriteFile(in.TokenFile, []byte("acme-token-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err := in.Prepare(ctx, a.state); err != nil {
		t.Fatalf("enrolling again after expiry: %v", err)
	}
	if fake.Enrolls != 2 || !a.state.Key.Equal(key) || a.state.Sequence != seq {
		t.Fatalf("enrolls %d, key kept %v, sequence %d want %d", fake.Enrolls, a.state.Key.Equal(key), a.state.Sequence, seq)
	}
	// ingest refuses the renewal, and a new token enrolls again
	in.Now = time.Now
	fake.Mu.Lock()
	fake.RenewStatus, fake.Token = http.StatusForbidden, "acme-token-3"
	fake.Mu.Unlock()
	in.renewNow = true
	if err := in.Prepare(ctx, a.state); err == nil {
		t.Fatal("a refused renewal was not reported")
	}
	// a refused certificate is revoked or unknown, so recovery isnt tried
	fake.Mu.Lock()
	fake.NoRecover = false
	fake.Mu.Unlock()
	before := fake.RecoverRequests
	if err := os.WriteFile(in.TokenFile, []byte("acme-token-3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.Prepare(ctx, a.state); err != nil || fake.Enrolls != 3 || fake.RecoverRequests != before {
		t.Fatalf("enrolling again after a refusal: %v, enrolls %d, recovery requests %d", err, fake.Enrolls, fake.RecoverRequests-before)
	}
}

// check that with an expired certificate the agent recovers with its key and no token, keeping its key, cluster and chain
func TestIngestRecovers(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	key, seq, cluster := a.state.Key, a.state.Sequence, a.state.ClusterID
	// the token is spent, so only recovery can bring the agent back
	in.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err := in.Prepare(ctx, a.state); err != nil {
		t.Fatalf("recovering after expiry: %v", err)
	}
	if fake.Recovers != 1 || fake.Enrolls != 1 || fake.EnrollRequests != 1 || !a.state.Key.Equal(key) || a.state.Sequence != seq || a.state.ClusterID != cluster {
		t.Fatalf("recovers %d, enrolls %d of %d, key kept %v, sequence %d want %d", fake.Recovers, fake.Enrolls, fake.EnrollRequests, a.state.Key.Equal(key), a.state.Sequence, seq)
	}
	// the new certificate works for sends
	in.Now = time.Now
	a.Snapshot(ctx, true)
	a.Drain(ctx)
	if len(fake.Snapshots) != 2 {
		t.Fatalf("got %d snapshots after recovery, want 2: %s", len(fake.Snapshots), a.Health().LastError)
	}
}

// check that recovery refused falls back to the token, and recovery that ingest is too busy for waits as long as asked without spending the token
func TestIngestRecoveryRefusedOrBusy(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	later := time.Now().Add(2 * time.Hour)
	in.Now = func() time.Time { return later }
	// busy: no enrollment, and nothing asked of ingest until the wait is over
	fake.Mu.Lock()
	fake.RecoverStatus, fake.RetryAfter, fake.Token = http.StatusServiceUnavailable, "120", "acme-token-2"
	fake.Mu.Unlock()
	if err := os.WriteFile(in.TokenFile, []byte("acme-token-2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.Prepare(ctx, a.state); err == nil || !strings.Contains(err.Error(), "asked the agent to wait") {
		t.Fatalf("a busy recovery: %v", err)
	}
	if fake.EnrollRequests != 1 || fake.RecoverRequests != 1 {
		t.Fatalf("enrollment requests %d, recovery requests %d, want 1 and 1", fake.EnrollRequests, fake.RecoverRequests)
	}
	later = later.Add(time.Minute)
	if err := in.Prepare(ctx, a.state); err == nil || fake.RecoverRequests != 1 {
		t.Fatalf("asked ingest again inside its Retry-After: %v, recovery requests %d", err, fake.RecoverRequests)
	}
	// refused: the new token enrolls the agent again
	later = later.Add(3 * time.Minute)
	fake.Mu.Lock()
	fake.RecoverStatus = http.StatusUnauthorized
	fake.Mu.Unlock()
	if err := in.Prepare(ctx, a.state); err != nil || fake.Enrolls != 2 {
		t.Fatalf("enrolling after refused recovery: %v, enrolls %d", err, fake.Enrolls)
	}
}

// check that recovery tries the pending key when ingest certified it in a rotation whose answer the agent never saved
func TestIngestRecoversPendingKey(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	pending, err := NewKey()
	if err != nil {
		t.Fatal(err)
	}
	a.state.PendingKey = pending
	// ingest certifies the pending key, the answer is lost
	fake.Mu.Lock()
	fake.Keys = append(fake.Keys, pending.Public().(ed25519.PublicKey))
	fake.Mu.Unlock()
	in.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	if err := in.Prepare(ctx, a.state); err != nil {
		t.Fatalf("recovering with the pending key: %v", err)
	}
	if !a.state.Key.Equal(pending) || a.state.PendingKey != nil || fake.Recovers != 1 {
		t.Fatalf("key is pending %v, pending left %v, recovers %d", a.state.Key.Equal(pending), a.state.PendingKey != nil, fake.Recovers)
	}
}

// check that a 429 or 503 with Retry-After holds sends back at least as long as asked, and one without keeps the jittered backoff
func TestIngestSendRetryAfter(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	now := time.Now()
	a.Now = func() time.Time { return now }
	in.Now = a.Now
	a.Snapshot(ctx, true)
	for _, c := range []struct {
		status      int
		header      string
		least, most time.Duration
	}{
		{http.StatusTooManyRequests, "900", 900 * time.Second, 990 * time.Second},
		{http.StatusServiceUnavailable, now.Add(10 * time.Minute).UTC().Format(http.TimeFormat), 10*time.Minute - time.Second, 11 * time.Minute},
		{http.StatusServiceUnavailable, "", minBackoff / 2, minBackoff},
	} {
		fake.Mu.Lock()
		fake.Status, fake.RetryAfter = c.status, c.header
		fake.Mu.Unlock()
		a.mu.Lock()
		a.nextTry, a.backoff = time.Time{}, 0
		a.mu.Unlock()
		a.Drain(ctx)
		a.mu.Lock()
		wait := a.nextTry.Sub(now)
		a.mu.Unlock()
		if wait < c.least || wait > c.most {
			t.Errorf("%d with Retry-After %q: waits %s, want %s to %s", c.status, c.header, wait, c.least, c.most)
		}
	}
}

// flakyStore is a MemoryStore whose saves fail while fail is set
type flakyStore struct {
	MemoryStore
	fail bool
}

func (f *flakyStore) Save(ctx context.Context, st *State) error {
	if f.fail {
		return errors.New("the API server is briefly unavailable")
	}
	return f.MemoryStore.Save(ctx, st)
}

// check that a certificate goes live only once saved, and one ingest gave but that couldnt be saved is saved at the next check, not asked for again
func TestIngestSavesBeforeUse(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("acme-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	store := &flakyStore{fail: true}
	st, _ := store.Load(ctx, time.Now())
	in := &Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Fingerprint: func(context.Context) (string, error) { return "kube-system-uid", nil }}
	if err := in.Prepare(ctx, st); err == nil {
		t.Fatal("a failed save was not reported")
	}
	if in.Ready() || len(st.Cert) != 0 {
		t.Fatal("the certificate went live before it was saved")
	}
	store.fail = false
	if err := in.Prepare(ctx, st); err != nil {
		t.Fatal(err)
	}
	saved, _ := store.Load(ctx, time.Now())
	if !in.Ready() || fake.Enrolls != 1 || len(saved.Cert) == 0 {
		t.Fatalf("ready %v, enrolls %d, saved certificate %d bytes", in.Ready(), fake.Enrolls, len(saved.Cert))
	}
}

// check that the new key is saved before ingest sees it and used again after a failed rotation, and a failing rotation still renews the current key
func TestIngestRotationFailure(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	a, in := newIngestAgent(t, fake, "acme-token")
	old := a.state.Key
	fake.Mu.Lock()
	fake.RefuseNewKeys = true
	fake.Mu.Unlock()
	in.RotateAfter = 20 * time.Minute
	// rotation is due, and so is renewal
	in.Now = func() time.Time { return time.Now().Add(31 * time.Minute) }
	err := in.Prepare(ctx, a.state)
	if err == nil || !strings.Contains(err.Error(), "the current key was renewed instead") {
		t.Fatalf("got %v, want a rotation error with the current key renewed", err)
	}
	if fake.Renewals != 1 || !a.state.Key.Equal(old) {
		t.Fatalf("renewals %d, key changed %v", fake.Renewals, !a.state.Key.Equal(old))
	}
	saved, _ := a.Store.Load(ctx, time.Now())
	if saved.PendingKey == nil {
		t.Fatal("the new key was not saved before ingest was asked to certify it")
	}
	pending := saved.PendingKey
	// ingest fixed, the same pending key is certified and becomes the key
	fake.Mu.Lock()
	fake.RefuseNewKeys = false
	fake.Mu.Unlock()
	if err := in.Prepare(ctx, a.state); err != nil {
		t.Fatal(err)
	}
	if !a.state.Key.Equal(pending) || a.state.PendingKey != nil {
		t.Fatal("the saved pending key did not become the key")
	}
}

// check that ingest's clients are made once and reused, not one transport per request
func TestIngestReusesClients(t *testing.T) {
	in := &Ingest{}
	mutual, plain := in.client(true), in.client(false)
	if in.client(true) != mutual || in.client(false) != plain || mutual == plain {
		t.Fatal("clients are not kept")
	}
}

// check that an answer's raw text never reaches a log, only a JSON error field without control characters or a credential
func TestIngestMessage(t *testing.T) {
	aws := "AK" + "IA" + strings.Repeat("Q", 16)
	for in, want := range map[string]string{
		`raw text quoting {"token":"x"}`:             "(no error message)",
		`{"error":"bad\u0007 field"}`:                "bad field",
		`{"error":"key ` + aws + ` is not allowed"}`: "(an error message that looked like it held a credential, left out)",
	} {
		if got := message(strings.NewReader(in)); got != want {
			t.Errorf("message(%q) = %q, want %q", in, got, want)
		}
	}
}

// check that a 200 whose answer cant be used marks the token spent, says a new token is needed and sends it no more, and a new token enrolls
func TestIngestSpentToken(t *testing.T) {
	ctx := context.Background()
	fake := agentconformance.New(t, "acme-token", time.Hour)
	fake.EnrollBody = "not the enrollment JSON"
	a, in := newIngestAgent(t, fake, "acme-token")
	if in.Ready() || !strings.Contains(a.Health().LastError, "put a new token in the token Secret") {
		t.Fatalf("ready %v, last error %q", in.Ready(), a.Health().LastError)
	}
	for range 3 {
		if err := in.Prepare(ctx, a.state); !errors.Is(err, errSpentToken) {
			t.Fatalf("got %v, want the spent-token error", err)
		}
	}
	if fake.EnrollRequests != 1 {
		t.Fatalf("the spent token was sent %d times, want once", fake.EnrollRequests)
	}
	fake.Mu.Lock()
	fake.EnrollBody, fake.Token = "", "acme-token-2"
	fake.Mu.Unlock()
	if err := os.WriteFile(in.TokenFile, []byte("acme-token-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.Prepare(ctx, a.state); err != nil || !in.Ready() {
		t.Fatalf("a new token did not enroll: %v", err)
	}
}

// check that an error holding a credential shape is neither kept for health nor logged
func TestFailScreensCredentials(t *testing.T) {
	a, _ := newTestAgent(t, &fakeDest{outcome: Delivered})
	var logs bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&logs, nil))
	key := "AK" + "IA" + strings.Repeat("Q", 16)
	a.fail("send", errors.New("ingest answered: key "+key+" is not allowed"))
	if strings.Contains(a.Health().LastError, key) || strings.Contains(logs.String(), key) {
		t.Fatalf("the credential was kept: %q\n%s", a.Health().LastError, logs.String())
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
