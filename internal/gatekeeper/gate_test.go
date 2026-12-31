// tests the gatekeeper end to end in one process: the real ingest client against the fake ingest, snapshots posted the way the collector posts them

package gatekeeper

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"hash/fnv"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/cryptotest"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/pkg/agentconformance"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	"setdrift.io/setdrift-engine/pkg/snapshot/seal"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

const testFingerprint = "3f8a2b1c-9d4e-4f6a-8b7c-0d1e2f3a4b5c"

// fakeKey has an AWS access key ID's shape and is no one's, put together here so no file holds it whole, AWS's documented example isnt a credential
var fakeKey = "AKIA" + "SHOPDEMO7KEY2345"

// rig is one gatekeeper with its fake ingest, its directory and everything it logged
type rig struct {
	t      *testing.T
	fake   *agentconformance.Ingest
	gate   *Gate
	server *httptest.Server
	dir    string
	log    *bytes.Buffer
	// how far the gatekeeper's clock is ahead of the wall clock
	skew *atomic.Int64
}

// start gives back a gatekeeper on dir, a new one each call, as after a restart, the directory and the fake ingest stay
func start(t *testing.T, fake *agentconformance.Ingest, dir, acknowledge string) *rig {
	t.Helper()
	tokenFile := filepath.Join(dir, "token")
	if _, err := os.Stat(tokenFile); err != nil {
		if err := os.WriteFile(tokenFile, []byte(fake.Token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(fake.CAPEM)
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	buf := &uplink.Buffer{Dir: filepath.Join(dir, "buffer"), MaxBytes: 200 << 20, MaxAge: 24 * time.Hour, Log: log}
	if err := buf.Open(); err != nil {
		t.Fatal(err)
	}
	skew := &atomic.Int64{}
	g := &Gate{Now: func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }, Auth: testVerifier(t), Buffer: buf, Store: &uplink.FileStore{Path: filepath.Join(dir, "state", "state.json")}, Dir: filepath.Join(dir, "gate"), Acknowledge: acknowledge,
		Version: "v0.1.0-test", Log: log}
	up := &uplink.Ingest{URL: fake.URL(), RootCAs: pool, TokenFile: tokenFile, Store: g.Store, Fingerprint: g.Fingerprint,
		Version: "v0.1.0-test", Log: log, Buffered: g.Pending,
		HasCredential: func(s string) bool { return contract.Detect(s) != "" }, Now: g.Now}
	g.Uplink = up
	// the uplink's TLS connections are closed in the cleanup, before the fake ingest's, so none closes itself after the test, reading crypto randomness the next test has set
	t.Cleanup(up.CloseIdleConnections)
	if err := g.Init(context.Background()); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	return &rig{t: t, fake: fake, gate: g, server: srv, dir: dir, log: logs, skew: skew}
}

// seed gives back the test's own seed for cryptotest.SetGlobalRandom, from its name, so each test's keys differ from another's and are the same every run
func seed(t *testing.T) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(t.Name()))
	return h.Sum64()
}

// settled fails the test if a goroutine it started still runs once its cleanups are done, a server, client or connection left open
// call it right after cryptotest.SetGlobalRandom, so it runs after the test's other cleanups and before the randomness is put back
// a goroutine left running past the test races the next test's SetGlobalRandom, as a TLS connection closing itself does
func settled(t *testing.T) {
	t.Helper()
	before := goroutines()
	t.Cleanup(func() {
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for {
			var left []string
			for id, stack := range goroutines() {
				if _, ok := before[id]; !ok {
					left = append(left, stack)
				}
			}
			if len(left) == 0 {
				return
			}
			select {
			case <-tick.C:
			case <-deadline.C:
				sort.Strings(left)
				t.Errorf("%d goroutines the test started still run after it:\n%s", len(left), strings.Join(left, "\n\n"))
				return
			}
		}
	})
}

// goroutines gives back every goroutine's stack by its id, the one calling it left out
func goroutines() map[string]string {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	out := map[string]string{}
	for i, g := range strings.Split(string(buf), "\n\n") {
		if i == 0 {
			continue
		}
		id, _, _ := strings.Cut(strings.TrimPrefix(g, "goroutine "), " ")
		out[id] = g
	}
	return out
}

// shot gives back a collector's snapshot body with a new id, sealed with a throwaway key's chain as the collector does, after mut changed it
func shot(t *testing.T, mut func(*snapshotv1alpha1.Snapshot)) (string, []byte) {
	t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	s := &snapshotv1alpha1.Snapshot{
		Id: id, CapturedAt: timestamppb.Now(),
		Cluster:  &snapshotv1alpha1.Cluster{Name: "acme"},
		Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent", Version: "v0.5.0-test"},
		Resources: []*snapshotv1alpha1.Resource{{ApiVersion: "v1", Kind: "ConfigMap", Namespace: "shop", Name: "web",
			ManifestJson: `{"apiVersion":"v1","data":{"color":"teal"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`}},
	}
	if mut != nil {
		mut(s)
	}
	// the collector's own sequence and previous hash, which the gatekeeper must replace with its chain
	raw, err := seal.Seal(s, seal.Chain{Fingerprint: testFingerprint, Sequence: 41, Previous: "collector"})
	if err != nil {
		t.Fatal(err)
	}
	z, err := seal.Compress(raw)
	if err != nil {
		t.Fatal(err)
	}
	return id, z
}

// planted puts the fake credential in the ConfigMap, as if the collector's detector had missed it
func planted(s *snapshotv1alpha1.Snapshot) {
	s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"notes":"` + fakeKey + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
}

// post sends a body the way the collector does and gives back the status and the lockdown header
func (r *rig) post(body []byte) (int, string) {
	r.t.Helper()
	return r.postAs(body, "Bearer "+collectorToken(r.t))
}

// postAs sends a body with the Authorization header given, empty sends none
func (r *rig) postAs(body []byte, authorization string) (int, string) {
	r.t.Helper()
	res := r.send(body, authorization)
	return res.StatusCode, res.Header.Get(HeaderLockdown)
}

// retryAfter posts a body the way the collector does and gives back the status and the Retry-After in seconds, -1 when theres none
func (r *rig) retryAfter(body []byte) (int, int) {
	r.t.Helper()
	res := r.send(body, "Bearer "+collectorToken(r.t))
	h := res.Header.Get("Retry-After")
	if h == "" {
		return res.StatusCode, -1
	}
	secs, err := strconv.Atoi(h)
	if err != nil {
		r.t.Fatalf("Retry-After %q", h)
	}
	return res.StatusCode, secs
}

// send posts a body and gives back the answer, its body read and closed
func (r *rig) send(body []byte, authorization string) *http.Response {
	r.t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.server.URL+PathSnapshots, bytes.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	res, err := r.server.Client().Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)
	return res
}

// ahead moves the gatekeeper's clock d further ahead
func (r *rig) ahead(d time.Duration) { r.skew.Add(int64(d)) }

// status reads the readiness probe's endpoint
func (r *rig) status() (int, string) {
	r.t.Helper()
	res, err := r.server.Client().Get(r.server.URL + PathStatus)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// received gives back the snapshots the fake ingest stored, decoded
func (r *rig) received() []*snapshotv1alpha1.Snapshot {
	r.t.Helper()
	r.fake.Mu.Lock()
	defer r.fake.Mu.Unlock()
	var out []*snapshotv1alpha1.Snapshot
	for _, req := range r.fake.Snapshots {
		s, err := snapshot.Unmarshal(req.Body)
		if err != nil {
			r.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// check that a snapshot posted without a Content-Length, chunked, is read whole and forwarded, the buffer is sized from the length only when theres one
func TestChunkedSubmit(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, body := shot(t, nil)
	req, err := http.NewRequest(http.MethodPost, r.server.URL+PathSnapshots, io.MultiReader(bytes.NewReader(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+collectorToken(t))
	res, err := r.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if req.ContentLength != 0 || res.StatusCode != http.StatusOK || len(r.received()) != 1 {
		t.Fatalf("chunked snapshot: %d, length %d\n%s", res.StatusCode, req.ContentLength, r.log)
	}
}

// check that a Content-Length of a terabyte with a short body sizes nothing from it, and the body is read whole
func TestContentLengthHeldToLimit(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, PathSnapshots, strings.NewReader("acme"))
	req.ContentLength = 1 << 40
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	body, err := readBody(req)
	runtime.ReadMemStats(&after)
	if err != nil || string(body) != "acme" {
		t.Fatalf("got %q, %v", body, err)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > contract.MaxCompressed {
		t.Fatalf("a 4-byte body allocated %d MiB", got>>20)
	}
}

// check that a body of one byte past the compressed limit is read to that byte and locks down as too large, not as a cut-off snapshot
func TestBodyOnePastLimit(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	if code, _ := r.post(make([]byte, contract.MaxCompressed+1)); code != http.StatusLocked {
		t.Fatalf("got %d\n%s", code, r.log)
	}
	if l := r.gate.Locked(); l == nil || l.Rule != "body-too-large" {
		t.Fatalf("lockdown %+v", l)
	}
}

// check that clean snapshots are forwarded, signed with the gatekeeper's key and chained by the gatekeeper, not the collector
func TestForwardsAndChains(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	id1, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("first snapshot: %d\n%s", code, r.log)
	}
	_, b2 := shot(t, nil)
	if code, _ := r.post(b2); code != http.StatusOK {
		t.Fatalf("second snapshot: %d\n%s", code, r.log)
	}
	got := r.received()
	if len(got) != 2 || got[0].GetId() != id1 {
		t.Fatalf("ingest stored %d snapshots", len(got))
	}
	if got[0].GetSequence() != 1 || got[1].GetSequence() != 2 || got[0].GetPreviousSnapshotSha256() != "" {
		t.Fatalf("sequences %d, %d and first previous %q, the collector's chain leaked through", got[0].GetSequence(), got[1].GetSequence(), got[0].GetPreviousSnapshotSha256())
	}
	fake.Mu.Lock()
	first, sig, key := fake.Snapshots[0].Body, fake.Snapshots[0].Signature, fake.Keys[len(fake.Keys)-1]
	fake.Mu.Unlock()
	if got[1].GetPreviousSnapshotSha256() != seal.SHA256(first) {
		t.Fatal("the second snapshot doesn't name the first")
	}
	if got[0].GetClusterId() == "" || got[0].GetClusterFingerprint() != testFingerprint {
		t.Fatalf("cluster id %q fingerprint %q", got[0].GetClusterId(), got[0].GetClusterFingerprint())
	}
	rawSig, _ := base64.StdEncoding.DecodeString(sig)
	sum := sha256.Sum256(first)
	if !ed25519.Verify(key, sum[:], rawSig) {
		t.Fatal("the signature isn't the enrolled key's")
	}
	if code, text := r.status(); code != http.StatusOK || !strings.HasPrefix(text, "ok") {
		t.Fatalf("status %d %q", code, text)
	}
}

// check the lockdown: a planted credential stops everything, the pod's status names the rule and the place and never the value,
// ingest gets nothing but a health line with the rule code, and it holds across a restart until its acknowledged
func TestLockdownAndAcknowledge(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, clean1 := shot(t, nil)
	if code, _ := r.post(clean1); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	_, bad := shot(t, planted)
	code, id := r.post(bad)
	if code != http.StatusLocked || len(id) != 8 {
		t.Fatalf("planted credential: %d, lockdown %q", code, id)
	}
	// everything after it is held too
	_, clean2 := shot(t, nil)
	if code, _ := r.post(clean2); code != http.StatusLocked {
		t.Fatalf("a clean snapshot during lockdown: %d", code)
	}
	code, text := r.status()
	if code != http.StatusServiceUnavailable || !strings.Contains(text, id) || !strings.Contains(text, "credential:aws-key") ||
		!strings.Contains(text, "ConfigMap shop/web") || !strings.Contains(text, "data.notes") || !strings.Contains(text, "gatekeeper.acknowledge="+id) {
		t.Fatalf("status %d %q", code, text)
	}
	r.gate.Tick(context.Background())
	fake.Mu.Lock()
	health := fake.Health[len(fake.Health)-1]["last_error"].(string)
	topology := fake.Health[len(fake.Health)-1]["topology"]
	stored := len(fake.Snapshots)
	fake.Mu.Unlock()
	if stored != 1 {
		t.Fatalf("ingest stored %d snapshots, the lockdown let one through", stored)
	}
	if topology != "split" {
		t.Fatalf("the gatekeeper's health says topology %v, want split", topology)
	}
	if !strings.Contains(health, "gatekeeper lockdown "+id) || !strings.Contains(health, "credential:aws-key") || strings.Contains(health, "shop") {
		t.Fatalf("health %q", health)
	}
	for name, s := range map[string]string{"log": r.log.String(), "status": text, "health": health} {
		if strings.Contains(s, fakeKey) {
			t.Fatalf("the %s holds the planted value", name)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "gate", lockFile)); bytes.Contains(b, []byte(fakeKey)) || len(b) == 0 {
		t.Fatal("the lockdown record is missing or holds the planted value")
	}

	// a restart without the acknowledgment stays locked
	r = start(t, fake, dir, "")
	if code, _ := r.post(clean2); code != http.StatusLocked {
		t.Fatalf("after a restart: %d", code)
	}
	// another id doesnt open it
	r = start(t, fake, dir, "00000000")
	if code, _ := r.post(clean2); code != http.StatusLocked {
		t.Fatalf("after the wrong acknowledgment: %d", code)
	}
	// the right one does: the offender is refused for good, without a new lockdown, and the held snapshot goes through
	r = start(t, fake, dir, id)
	if code, got := r.post(bad); code != http.StatusUnprocessableEntity || got != id {
		t.Fatalf("the acknowledged snapshot: %d %q", code, got)
	}
	if code, _ := r.post(clean2); code != http.StatusOK {
		t.Fatalf("after the acknowledgment: %d\n%s", code, r.log)
	}
	got := r.received()
	if len(got) != 2 || got[1].GetSequence() != 2 {
		t.Fatalf("ingest stored %d snapshots", len(got))
	}
	// the same cause in a new snapshot locks down again, with a new id
	_, bad2 := shot(t, planted)
	if code, id2 := r.post(bad2); code != http.StatusLocked || id2 == id {
		t.Fatalf("a second planted credential: %d %q", code, id2)
	}
}

// check that an acknowledgment still works when the lockdown record went with the pod, as on an emptyDir
func TestAcknowledgeWithoutRecord(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, bad := shot(t, planted)
	_, id := r.post(bad)
	r = start(t, fake, t.TempDir(), id)
	if code, _ := r.post(bad); code != http.StatusUnprocessableEntity {
		t.Fatalf("the acknowledged snapshot on a new volume: %d", code)
	}
	if r.gate.Locked() != nil {
		t.Fatal("locked down again")
	}
}

// check each contract deviation the task names over the wire: an extra field and an oversized object
func TestDeviationsLockDown(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	for name, mut := range map[string]func(*snapshotv1alpha1.Snapshot){
		"extra field": func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[0].ManifestJson = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"},"smuggled":"x"}`
		},
		"oversized object": func(s *snapshotv1alpha1.Snapshot) {
			s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"blob":"` + strings.Repeat("a", 2<<20) + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
		},
		"another cluster": func(_ *snapshotv1alpha1.Snapshot) {},
	} {
		t.Run(name, func(t *testing.T) {
			fake := agentconformance.New(t, "acme-token", time.Hour)
			r := start(t, fake, t.TempDir(), "")
			_, first := shot(t, nil)
			if code, _ := r.post(first); code != http.StatusOK {
				t.Fatalf("clean snapshot: %d", code)
			}
			_, bad := shot(t, mut)
			if name == "another cluster" {
				// a body thats not a snapshot at all, and then one from another cluster
				bad = []byte("not a snapshot")
			}
			if code, _ := r.post(bad); code != http.StatusLocked {
				t.Fatalf("%d", code)
			}
			if len(r.received()) != 1 {
				t.Fatal("it reached ingest")
			}
		})
	}
}

// check that a snapshot whose check reads all it may is answered with try again later and never locks down, and the next snapshot that fits is forwarded
func TestCheckReadNotLockdown(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, big := shot(t, func(s *snapshotv1alpha1.Snapshot) {
		s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"notes":"` + strings.Repeat("the shop's settings, region us-east-1 ", 200) + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
	})
	restore := contract.SetCheckRead(1000)
	code, id := r.post(big)
	restore()
	if code != http.StatusServiceUnavailable || id != "" {
		t.Fatalf("got %d, lockdown %q, want 503 and none", code, id)
	}
	if code, _ := r.status(); code != http.StatusOK {
		t.Fatalf("the gatekeeper isnt ready after it: %d", code)
	}
	if code, _ := r.post(big); code != http.StatusOK || len(r.received()) != 1 {
		t.Fatalf("the same snapshot with the full budget: %d", code)
	}
}

// check that a check that reads all it may answers with a Retry-After and says why in the health the gatekeeper reports, so SetDrift shows why no snapshot arrives
func TestCheckReadSaysWhy(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, big := shot(t, func(s *snapshotv1alpha1.Snapshot) {
		s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"notes":"` + strings.Repeat("the shop's settings, region us-east-1 ", 200) + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
	})
	restore := contract.SetCheckRead(1000)
	code, secs := r.retryAfter(big)
	restore()
	if code != http.StatusServiceUnavailable || secs < int(slowWait/time.Second) {
		t.Fatalf("got %d with Retry-After %d, want 503 with %d", code, secs, int(slowWait/time.Second))
	}
	if got := r.gate.Health().LastError; !strings.Contains(got, contract.RuleSlow) || strings.Contains(got, "shop") {
		t.Fatalf("health %q", got)
	}
}

// check that a body that passed its check and is waiting for ingest is sent on the collector's next try without being checked again, and that a try after it was delivered is answered delivered and never sent twice
func TestPassedNotCheckedAgain(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	// a first snapshot enrolls
	_, first := shot(t, nil)
	if code, _ := r.post(first); code != http.StatusOK {
		t.Fatalf("first: %d", code)
	}
	fake.Mu.Lock()
	fake.Status = http.StatusServiceUnavailable
	fake.Mu.Unlock()
	_, b := shot(t, nil)
	if code, _ := r.post(b); code != http.StatusServiceUnavailable {
		t.Fatalf("ingest down: %d", code)
	}
	fake.Mu.Lock()
	fake.Status = 0
	fake.Mu.Unlock()
	// a check now would read past what it may and answer 503, so a 200 says it wasnt checked again
	restore := contract.SetCheckRead(1)
	defer restore()
	r.ahead(time.Hour)
	if code, _ := r.post(b); code != http.StatusOK {
		t.Fatalf("the try after ingest came back: %d\n%s", code, r.log)
	}
	if code, _ := r.post(b); code != http.StatusOK || len(r.received()) != 2 {
		t.Fatalf("the try after it was delivered: %d, ingest has %d", code, len(r.received()))
	}
	if !strings.Contains(r.log.String(), "without checking it again") {
		t.Fatal("the log doesnt say it wasnt checked again")
	}
}

// check that a snapshot the prescan finds too costly to check is refused for good, never locks down, says why in health without the place, and the next snapshot goes through
func TestCostlyRefusedNotLockdown(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, costly := shot(t, func(s *snapshotv1alpha1.Snapshot) {
		s.Resources[0].ManifestJson = `{"apiVersion":"v1","data":{"notes":"` + strings.Repeat("the shop's settings, region us-east-1 ", 200) + `"},"kind":"ConfigMap","metadata":{"name":"web","namespace":"shop"}}`
	})
	restore := contract.SetPrescanBudget(1000)
	res := r.send(costly, "Bearer "+collectorToken(t))
	restore()
	if res.StatusCode != http.StatusUnprocessableEntity || res.Header.Get(HeaderLockdown) != "" || res.Header.Get("Retry-After") != "" {
		t.Fatalf("got %d, lockdown %q, Retry-After %q, want 422 and neither", res.StatusCode, res.Header.Get(HeaderLockdown), res.Header.Get("Retry-After"))
	}
	if code, _ := r.status(); code != http.StatusOK {
		t.Fatalf("the gatekeeper isnt ready after it: %d", code)
	}
	h := r.gate.Health()
	if !strings.Contains(h.LastError, contract.RuleCostly) || !strings.Contains(h.LastError, "MiB of reading") || strings.Contains(h.LastError, "shop") || h.DroppedSnapshots != 1 {
		t.Fatalf("health %+v", h)
	}
	if !strings.Contains(r.log.String(), "ConfigMap shop/web: data.notes") {
		t.Fatalf("the log doesnt name the place:\n%s", r.log)
	}
	_, clean := shot(t, nil)
	if code, _ := r.post(clean); code != http.StatusOK || len(r.received()) != 1 {
		t.Fatalf("the next snapshot: %d", code)
	}
}

// check that a snapshot naming another cluster than the first one locks down
func TestFingerprintPinned(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, first := shot(t, nil)
	if code, _ := r.post(first); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	other := func() []byte {
		s := &snapshotv1alpha1.Snapshot{Id: uuid.Must(uuid.NewV7()).String(), CapturedAt: timestamppb.Now(),
			Producer: &snapshotv1alpha1.Producer{Name: "setdrift-agent"}}
		raw, _ := seal.Seal(s, seal.Chain{Fingerprint: "11111111-2222-4333-8444-555555555555"})
		z, _ := seal.Compress(raw)
		return z
	}()
	// the pin holds across a restart
	r = start(t, fake, dir, "")
	if code, _ := r.post(other); code != http.StatusLocked {
		t.Fatalf("another cluster's snapshot: %d", code)
	}
	if l := r.gate.Locked(); l == nil || l.Rule != "bad-fingerprint" {
		t.Fatalf("%+v", l)
	}
}

// check that after a restart nothing is sealed or sent until ingest has answered this run, so a cluster back from zero nodes sends only once its link is proven
func TestSealsNothingUntilIngestAnswers(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("first snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.HealthStatus = http.StatusServiceUnavailable
	fake.Mu.Unlock()
	r = start(t, fake, dir, "")
	_, b2 := shot(t, nil)
	if code, _ := r.post(b2); code != http.StatusServiceUnavailable {
		t.Fatalf("ingest unreached: %d", code)
	}
	if r.gate.Pending() != 0 {
		t.Fatal("a snapshot was sealed before ingest answered")
	}
	fake.Mu.Lock()
	fake.HealthStatus = 0
	fake.Mu.Unlock()
	r.ahead(maxBackoff)
	if code, _ := r.post(b2); code != http.StatusOK {
		t.Fatalf("ingest back: %d\n%s", code, r.log)
	}
	got := r.received()
	if len(got) != 2 || got[1].GetSequence() != 2 {
		t.Fatalf("ingest stored %d snapshots", len(got))
	}
}

// check that a restarted gatekeeper's first tick, which run makes once its listening, reports to ingest, so the cluster shows as back at once
func TestReportsHealthOnStart(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("first snapshot: %d", code)
	}
	fake.Mu.Lock()
	before := len(fake.Health)
	fake.Mu.Unlock()
	r = start(t, fake, dir, "")
	// Init asks ingest nothing, it runs before the gatekeeper listens
	fake.Mu.Lock()
	if len(fake.Health) != before {
		t.Fatalf("health reports from Init: %d", len(fake.Health)-before)
	}
	fake.Mu.Unlock()
	r.gate.Tick(context.Background())
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if len(fake.Health) != before+1 {
		t.Fatalf("health reports on start: %d", len(fake.Health)-before)
	}
}

// check that while ingest is down the sealed snapshot waits, and that a retry, a restart and a newer snapshot all keep the chain whole
func TestIngestDownKeepsTheChain(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.Status = http.StatusServiceUnavailable
	fake.Mu.Unlock()
	_, b2 := shot(t, nil)
	for range 2 {
		if code, _ := r.post(b2); code != http.StatusServiceUnavailable {
			t.Fatalf("ingest down: %d", code)
		}
	}
	if r.gate.Pending() != 1 {
		t.Fatal("no pending snapshot")
	}
	// a restart keeps the pending snapshot
	r = start(t, fake, dir, "")
	if r.gate.Pending() != 1 {
		t.Fatal("the pending snapshot didn't survive a restart")
	}
	fake.Mu.Lock()
	fake.Status = 0
	fake.Mu.Unlock()
	// the collector dropped the second and sends a third: the pending second goes first
	_, b3 := shot(t, nil)
	if code, _ := r.post(b3); code != http.StatusOK {
		t.Fatalf("after ingest came back: %d\n%s", code, r.log)
	}
	got := r.received()
	if len(got) != 3 {
		t.Fatalf("ingest stored %d snapshots", len(got))
	}
	for i, s := range got {
		if s.GetSequence() != uint64(i+1) {
			t.Fatalf("snapshot %d has sequence %d", i, s.GetSequence())
		}
	}
	if r.gate.Pending() != 0 {
		t.Fatal("a snapshot is still pending")
	}
}

// check the soak's catch-up: ingest's 429 with a Retry-After holds the gatekeeper off ingest that long, and the collector is told so
// nothing reaches ingest or is checked while its held, nothing is dropped, and the held snapshot goes first once the wait is over
func TestRetryAfterHoldsOffIngest(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.Status, fake.RetryAfter = http.StatusTooManyRequests, "600"
	fake.Mu.Unlock()
	id2, b2 := shot(t, nil)
	// ingest asked for 10 minutes, the gatekeeper waits that and up to a tenth more
	code, secs := r.retryAfter(b2)
	if code != http.StatusServiceUnavailable || secs < 600 || secs > 661 {
		t.Fatalf("ingest's 429: %d, Retry-After %d", code, secs)
	}
	// ingest would take it now, but the gatekeeper doesnt ask before the wait is over, and doesnt read a new snapshot either
	fake.Mu.Lock()
	fake.Status, fake.RetryAfter = 0, ""
	fake.Mu.Unlock()
	r.ahead(5 * time.Minute)
	_, b3 := shot(t, planted)
	code, left := r.retryAfter(b3)
	if code != http.StatusServiceUnavailable || left < 1 || left > secs-299 {
		t.Fatalf("while held: %d, Retry-After %d after %d", code, left, secs)
	}
	if len(r.received()) != 1 || r.gate.Pending() != 1 || r.gate.Locked() != nil {
		t.Fatalf("while held ingest stored %d, %d pending, lockdown %v", len(r.received()), r.gate.Pending(), r.gate.Locked())
	}
	// the planted credential is still checked once the wait is over, so holding off never lets a snapshot past the contract
	r.ahead(6 * time.Minute)
	_, b4 := shot(t, nil)
	if code, _ := r.post(b4); code != http.StatusOK {
		t.Fatalf("after the wait: %d\n%s", code, r.log)
	}
	got := r.received()
	if len(got) != 3 || got[1].GetId() != id2 || got[2].GetSequence() != 3 {
		t.Fatalf("ingest stored %d snapshots", len(got))
	}
	if code, _ := r.post(b3); code != http.StatusLocked {
		t.Fatalf("the planted credential after the wait: %d", code)
	}
}

// check that without a Retry-After the gatekeeper backs off on its own, doubling with jitter up to its most, and that a delivery resets it
func TestBackoffWithoutRetryAfter(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	r := start(t, fake, t.TempDir(), "")
	_, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	fake.Mu.Lock()
	fake.Status = http.StatusServiceUnavailable
	fake.Mu.Unlock()
	_, b2 := shot(t, nil)
	for i, most := range []time.Duration{minBackoff, 2 * minBackoff, 4 * minBackoff, 8 * minBackoff, 16 * minBackoff, maxBackoff, maxBackoff} {
		code, secs := r.retryAfter(b2)
		if code != http.StatusServiceUnavailable || secs < int(most/time.Second)/2 || secs > int(most/time.Second) {
			t.Fatalf("failure %d: %d, Retry-After %d, want between %s and %s", i+1, code, secs, most/2, most)
		}
		r.ahead(time.Duration(secs) * time.Second)
	}
	fake.Mu.Lock()
	fake.Status = 0
	fake.Mu.Unlock()
	if code, _ := r.post(b2); code != http.StatusOK {
		t.Fatalf("ingest back: %d", code)
	}
	fake.Mu.Lock()
	fake.Status = http.StatusServiceUnavailable
	fake.Mu.Unlock()
	_, b3 := shot(t, nil)
	if code, secs := r.retryAfter(b3); code != http.StatusServiceUnavailable || secs > int(minBackoff/time.Second) {
		t.Fatalf("after a delivery the backoff starts over: %d, Retry-After %d", code, secs)
	}
}

// check that sealed snapshots the single agent left in the buffer, from before the topology changed, go to ingest first and in order
func TestSendsWhatTheSingleAgentLeft(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, b1 := shot(t, nil)
	if code, _ := r.post(b1); code != http.StatusOK {
		t.Fatalf("clean snapshot: %d", code)
	}
	// the single agent, on the same volume with the same key, seals a second snapshot and stops before sending it
	st := *r.gate.state
	raw, _ := seal.Seal(&snapshotv1alpha1.Snapshot{Id: uuid.Must(uuid.NewV7()).String(), CapturedAt: timestamppb.Now()},
		seal.Chain{Fingerprint: testFingerprint, Sequence: 2, Previous: st.Previous, ClusterID: st.ClusterID, OrgID: st.OrgID})
	z, _ := seal.Compress(raw)
	sig := seal.Sign(st.Key, raw)
	st.Sequence, st.Previous = 2, sig.SHA256
	if err := r.gate.Store.Save(context.Background(), &st); err != nil {
		t.Fatal(err)
	}
	if err := r.gate.Buffer.Add(uplink.Entry{ID: "left", Sequence: 2, CapturedAt: time.Now(), Signature: sig, Body: z}, time.Now()); err != nil {
		t.Fatal(err)
	}
	r = start(t, fake, dir, "")
	_, b3 := shot(t, nil)
	if code, _ := r.post(b3); code != http.StatusOK {
		t.Fatalf("%d\n%s", code, r.log)
	}
	got := r.received()
	if len(got) != 3 || got[1].GetSequence() != 2 || got[2].GetSequence() != 3 || got[2].GetPreviousSnapshotSha256() != seal.SHA256(raw) {
		t.Fatalf("ingest stored %d snapshots", len(got))
	}
}

// check that a lockdown record that cant be read keeps the gatekeeper closed
func TestUnreadableRecordStaysClosed(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gate"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gate", lockFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := start(t, fake, dir, "")
	_, b := shot(t, nil)
	if code, _ := r.post(b); code != http.StatusLocked {
		t.Fatalf("%d", code)
	}
}

// check the canary answers anything, its only job is to be reachable when the policy isnt enforced
func TestCanary(t *testing.T) {
	srv := httptest.NewServer(Canary())
	defer srv.Close()
	res, err := http.Get(srv.URL + "/anything")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%v", err)
	}
	_ = res.Body.Close()
}

// check which saved lockdowns a gatekeeper drops at start: only an extra-field from an older contract, or from a record without one, like gatekeeper-v0.1.1's
func TestLoadLockAfterUpgrade(t *testing.T) {
	older := strconv.Itoa(contract.ContractVersion - 1)
	same := strconv.Itoa(contract.ContractVersion)
	newer := strconv.Itoa(contract.ContractVersion + 1)
	const at = `"at":"2026-12-28T19:00:00Z"`
	for _, c := range []struct {
		name, record string
		cleared      bool
	}{
		{"v0.1.1 extra-field", `{"id":"0a1b2c3d","rule":"extra-field","where":"spec.x",` + at + `,"acknowledged":false}`, true},
		{"older extra-field", `{"id":"0a1b2c3d","rule":"extra-field","where":"spec.x",` + at + `,"contract":` + older + `}`, true},
		{"older acknowledged extra-field", `{"id":"0a1b2c3d","rule":"extra-field",` + at + `,"acknowledged":true,"contract":` + older + `}`, false},
		{"same extra-field", `{"id":"0a1b2c3d","rule":"extra-field",` + at + `,"contract":` + same + `}`, false},
		{"newer extra-field", `{"id":"0a1b2c3d","rule":"extra-field",` + at + `,"contract":` + newer + `}`, false},
		{"v0.1.1 credential", `{"id":"0a1b2c3d","rule":"credential:aws-key","where":"ConfigMap shop/web",` + at + `}`, false},
		{"older credential", `{"id":"0a1b2c3d","rule":"credential:aws-key",` + at + `,"contract":` + older + `}`, false},
		{"contract 12 extra-field, main's and this contract's before it moved to 13", `{"id":"0a1b2c3d","rule":"extra-field",` + at + `,"contract":12}`, true},
		{"contract 12 inflate-limit", `{"id":"0a1b2c3d","rule":"inflate-limit",` + at + `,"contract":12}`, false},
		{"older oversized object", `{"id":"0a1b2c3d","rule":"object-too-large",` + at + `,"contract":` + older + `}`, false},
		{"negative contract", `{"id":"0a1b2c3d","rule":"extra-field",` + at + `,"contract":-1}`, false},
		{"contract not a number", `{"id":"0a1b2c3d","rule":"extra-field",` + at + `,"contract":"1"}`, false},
		{"no id", `{"rule":"extra-field",` + at + `}`, false},
		{"damaged", `{"id":"0a1b2c3d","rule":"extra-fi`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, lockFile)
			if err := os.WriteFile(path, []byte(c.record), 0o600); err != nil {
				t.Fatal(err)
			}
			var log bytes.Buffer
			g := &Gate{Dir: dir, Log: slog.New(slog.NewJSONHandler(&log, nil)), Now: time.Now}
			if err := g.loadLock(); err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(path)
			if c.cleared {
				if g.Locked() != nil || !os.IsNotExist(statErr) || !strings.Contains(log.String(), "lockdown cleared") {
					t.Fatalf("locked %v, record kept %v, log %s", g.Locked(), statErr == nil, log.String())
				}
				return
			}
			// an acknowledged record is kept, forwarding, so its snapshot is still refused for good
			acked := strings.Contains(c.record, `"acknowledged":true`)
			if g.lock == nil || (g.Locked() == nil) != acked || statErr != nil || strings.Contains(log.String(), "lockdown cleared") || g.cleared != "" {
				t.Fatalf("locked %v, record kept %v, log %s", g.Locked(), statErr == nil, log.String())
			}
		})
	}
}

// check a lockdown record names the contract that wrote it, so a later gatekeeper can tell schema skew from its own lockdown
func TestLockdownRecordsContract(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, bad := shot(t, planted)
	if code, _ := r.post(bad); code != http.StatusLocked {
		t.Fatalf("planted credential: %d", code)
	}
	b, err := os.ReadFile(filepath.Join(dir, "gate", lockFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(b, []byte(`"contract":`+strconv.Itoa(contract.ContractVersion))) {
		t.Fatalf("the record doesn't name the contract: %s", b)
	}
}

// check a lockdown cleared at start is said once in health, then health goes back to saying nothing
func TestClearedLockdownInHealth(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "gate"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := `{"id":"0a1b2c3d","rule":"extra-field","where":"spec.x","at":"2026-12-28T19:00:00Z","acknowledged":false}`
	if err := os.WriteFile(filepath.Join(dir, "gate", lockFile), []byte(record), 0o600); err != nil {
		t.Fatal(err)
	}
	r := start(t, fake, dir, "")
	if got := r.gate.Health().LastError; !strings.Contains(got, "lockdown 0a1b2c3d cleared") || strings.Contains(got, "spec.x") {
		t.Fatalf("health before the report %q", got)
	}
	// a tick before enrollment reports nothing, so the note stays
	r.gate.Tick(context.Background())
	if got := r.gate.Health().LastError; !strings.Contains(got, "lockdown 0a1b2c3d cleared") {
		t.Fatalf("health after a tick that reported nothing %q", got)
	}
	// a snapshot forwarded first, which enrolls, doesn't take the note away
	_, clean := shot(t, nil)
	if code, _ := r.post(clean); code != http.StatusOK {
		t.Fatalf("clean snapshot after the clear: %d", code)
	}
	r.gate.Tick(context.Background())
	fake.Mu.Lock()
	reported, _ := fake.Health[len(fake.Health)-1]["last_error"].(string)
	fake.Mu.Unlock()
	if !strings.Contains(reported, "lockdown 0a1b2c3d cleared") {
		t.Fatalf("ingest was told %q", reported)
	}
	if got := r.gate.Health().LastError; got != "" {
		t.Fatalf("health after the report %q, want it said once", got)
	}
}

// check that after a restart an identity refusal on any route is renewed at the collector's next try, with no tick
func TestRefusedCertificateRenews(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		for _, route := range []struct{ health, snapshots bool }{{true, false}, {false, true}, {true, true}} {
			fake := agentconformance.New(t, "acme-token", time.Hour)
			dir := t.TempDir()
			r := start(t, fake, dir, "")
			_, b1 := shot(t, nil)
			if got, _ := r.post(b1); got != http.StatusOK {
				t.Fatalf("first snapshot: %d", got)
			}
			fake.Mu.Lock()
			if route.health {
				fake.HealthStatus = code
			}
			if route.snapshots {
				fake.Status = code
			}
			fake.Mu.Unlock()
			r = start(t, fake, dir, "")
			_, b2 := shot(t, nil)
			if got, _ := r.post(b2); got != http.StatusServiceUnavailable {
				t.Fatalf("%d %+v: %d", code, route, got)
			}
			fake.Mu.Lock()
			fake.HealthStatus, fake.Status = 0, 0
			before := fake.Renewals
			fake.Mu.Unlock()
			r.ahead(maxBackoff)
			got, _ := r.post(b2)
			fake.Mu.Lock()
			if got != http.StatusOK || fake.Renewals != before+1 {
				t.Errorf("%d %+v: then %d with %d renewals", code, route, got, fake.Renewals-before)
			}
			fake.Mu.Unlock()
		}
	}
}

// check that a renewal that fails while the certificate still works is logged and the snapshot still goes out
func TestSendsWhileRenewalFails(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	fake := agentconformance.New(t, "acme-token", time.Hour)
	dir := t.TempDir()
	r := start(t, fake, dir, "")
	_, b1 := shot(t, nil)
	if got, _ := r.post(b1); got != http.StatusOK {
		t.Fatalf("first snapshot: %d", got)
	}
	fake.Mu.Lock()
	fake.RenewStatus = http.StatusInternalServerError
	fake.Mu.Unlock()
	r = start(t, fake, dir, "")
	r.ahead(40 * time.Minute)
	_, b2 := shot(t, nil)
	if got, _ := r.post(b2); got != http.StatusOK || !strings.Contains(r.log.String(), "renewal: ingest answered 500") {
		t.Fatalf("while renewal fails: %d\n%s", got, r.log)
	}
}

// check that a report ingest doesnt take before the first send holds the gatekeeper off, for as long as ingest asked and at least its own backoff
func TestHealthRefusalHoldsOffIngest(t *testing.T) {
	cryptotest.SetGlobalRandom(t, seed(t))
	settled(t)
	for _, c := range []struct {
		code       int
		retryAfter string
		least      int
	}{
		{http.StatusTooManyRequests, "600", 600},
		{http.StatusServiceUnavailable, "600", 600},
		{http.StatusTooManyRequests, "", 3},
		{http.StatusInternalServerError, "", 3},
		{http.StatusBadGateway, "", 3},
		{http.StatusForbidden, "", 3},
	} {
		fake := agentconformance.New(t, "acme-token", time.Hour)
		dir := t.TempDir()
		r := start(t, fake, dir, "")
		_, b1 := shot(t, nil)
		if got, _ := r.post(b1); got != http.StatusOK {
			t.Fatalf("first snapshot: %d", got)
		}
		fake.Mu.Lock()
		fake.HealthStatus, fake.RetryAfter = c.code, c.retryAfter
		fake.Mu.Unlock()
		r = start(t, fake, dir, "")
		_, b2 := shot(t, nil)
		code, secs := r.retryAfter(b2)
		if code != http.StatusServiceUnavailable || secs < c.least || r.gate.Pending() != 0 {
			t.Errorf("%d Retry-After %q: %d, Retry-After %d, %d sealed", c.code, c.retryAfter, code, secs, r.gate.Pending())
		}
	}
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
