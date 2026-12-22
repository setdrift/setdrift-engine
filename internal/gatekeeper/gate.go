// Package gatekeeper stands between the collector and SetDrift ingest: the only pod that can reach ingest, with no permission in the cluster
// this file is its server: takes each snapshot the collector posts, checks it, and seals, signs and forwards the ones that keep the contract
// one that doesnt locks the gatekeeper down, nothing is forwarded until the customer acknowledges it, and the gatekeeper needs no permission in the cluster for that, not forwarding is the lockdown
package gatekeeper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/agent"
	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// PathSnapshots is where the collector posts a snapshot, PathStatus is what the readiness probe reads
const (
	PathSnapshots = "/v1/snapshots"
	PathStatus    = "/statusz"
)

// the phrases the gatekeeper answers the collector with, fixed, so nothing ingest said reaches the collector
const (
	sayDelivered = "delivered"
	sayRefused   = "refused for good"
	sayLater     = "not now, try again"
	sayLocked    = "locked down"
	sayBusy      = "checking another snapshot"
)

// HeaderLockdown carries the lockdown id on a 423, so the collector's log names it
const HeaderLockdown = "X-SetDrift-Lockdown"

// Uplink is what the gatekeeper forwards through, agent.Ingest outside tests
type Uplink interface {
	Prepare(ctx context.Context, st *agent.State) error
	Ready() bool
	Send(ctx context.Context, e agent.Entry) (agent.Outcome, error)
	ReportHealth(ctx context.Context, h agent.Health) error
}

// Lockdown is the record of the deviation that stopped the gatekeeper, kept in its directory, it never holds a value
type Lockdown struct {
	// ID names the lockdown, the first 8 hex digits of a hash of the body and the rule, so the same snapshot posted again gives the same one
	ID string `json:"id"`
	// Rule is the contract rule's code
	Rule string `json:"rule"`
	// Where says which object and field, shown in the cluster only
	Where string `json:"where"`
	// SnapshotID is the snapshot's id when the body got far enough to have one
	SnapshotID string    `json:"snapshot_id,omitempty"`
	At         time.Time `json:"at"`
	// Acknowledged is set once the customer named the ID, the gatekeeper forwards again and refuses that one snapshot for good
	Acknowledged bool `json:"acknowledged"`
}

// Gate holds what one gatekeeper run needs, cmd/gatekeeper fills it from its flags
type Gate struct {
	// the key, certificate and chain between runs
	Store agent.Store
	// where checked snapshots go
	Uplink Uplink
	// Dir keeps the lockdown record, the cluster fingerprint and the one sealed snapshot waiting for ingest
	Dir string
	// Acknowledge is the lockdown id the customer acknowledged, from the chart's gatekeeper.acknowledge
	Acknowledge string
	Version     string
	Log         *slog.Logger
	// the clock, time.Now outside tests
	Now func() time.Time

	// held while a snapshot is checked and sent, one at a time
	busy sync.Mutex

	mu          sync.Mutex
	state       *agent.State
	fingerprint string
	lock        *Lockdown
	pending     *agent.Entry
	lastSend    time.Time
	lastErr     string
	refused     int
}

// the files in Dir
const (
	lockFile        = "lockdown.json"
	fingerprintFile = "cluster-fingerprint"
	pendingBody     = "pending.pb.zst"
	pendingMeta     = "pending.json"
)

// Init loads the state, the lockdown record, the fingerprint and the pending snapshot, and applies the acknowledgment
func (g *Gate) Init(ctx context.Context) error {
	if g.Now == nil {
		g.Now = time.Now
	}
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return err
	}
	st, err := g.Store.Load(ctx, g.Now())
	if err != nil {
		return err
	}
	g.state = st
	if b, err := os.ReadFile(filepath.Join(g.Dir, fingerprintFile)); err == nil && contract.IsUUID(string(b)) {
		g.fingerprint = string(b)
	}
	if err := g.loadLock(); err != nil {
		return err
	}
	if err := g.loadPending(ctx); err != nil {
		return err
	}
	// preparing the uplink when it can be, before the first snapshot theres no fingerprint to enroll with
	if err := g.Uplink.Prepare(ctx, g.state); err != nil {
		g.fail("prepare", err)
	}
	return nil
}

// loadLock reads the lockdown record and marks it acknowledged when the customer named its id
func (g *Gate) loadLock() error {
	b, err := os.ReadFile(filepath.Join(g.Dir, lockFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	l := &Lockdown{}
	// a record that cant be read keeps the gatekeeper closed, it never opens on a damaged file
	if err := json.Unmarshal(b, l); err != nil || l.ID == "" {
		l = &Lockdown{ID: "unreadable", Rule: "lockdown-record", Where: "the lockdown record could not be read", At: g.Now().UTC()}
	}
	g.lock = l
	if !l.Acknowledged && g.Acknowledge != "" && g.Acknowledge == l.ID {
		l.Acknowledged = true
		g.Log.Warn("lockdown acknowledged, forwarding again", "lockdown", l.ID, "rule", l.Rule)
		return g.saveLock()
	}
	if !l.Acknowledged {
		g.Log.Error("locked down, nothing is forwarded", "lockdown", l.ID, "rule", l.Rule, "where", l.Where)
	}
	return nil
}

// saveLock writes the lockdown record, the caller holds the lock or runs before the server starts
func (g *Gate) saveLock() error {
	b, err := json.Marshal(g.lock)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(g.Dir, lockFile), b)
}

// loadPending reads the sealed snapshot that was waiting for ingest when the gatekeeper last stopped
func (g *Gate) loadPending(ctx context.Context) error {
	meta, err := os.ReadFile(filepath.Join(g.Dir, pendingMeta))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	e := &agent.Entry{}
	if err := json.Unmarshal(meta, e); err != nil {
		return g.clearPending()
	}
	if e.Body, err = os.ReadFile(filepath.Join(g.Dir, pendingBody)); err != nil {
		return g.clearPending()
	}
	g.pending = e
	// checking if the gatekeeper stopped after keeping the sealed bytes and before saving the chain, if so the chain moves on to them now
	if e.Sequence == g.state.Sequence+1 {
		return g.advance(ctx, e)
	}
	// a pending snapshot from any other point of the chain can't be sent in order, so its dropped and the collector's copy is sealed again
	if e.Sequence != g.state.Sequence {
		g.Log.Warn("pending snapshot doesn't follow the chain, dropped", "sequence", e.Sequence, "chain", g.state.Sequence)
		return g.clearPending()
	}
	return nil
}

// advance moves the chain on to a sealed snapshot, the caller holds the lock or runs before the server starts
func (g *Gate) advance(ctx context.Context, e *agent.Entry) error {
	next := *g.state
	next.Sequence, next.Previous = e.Sequence, e.Signature.SHA256
	if err := g.Store.Save(ctx, &next); err != nil {
		return err
	}
	*g.state = next
	return nil
}

// savePending keeps a sealed snapshot until ingest has it, the body first, so the metadata never names a body that isnt there
func (g *Gate) savePending(e *agent.Entry) error {
	meta, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(g.Dir, pendingBody), e.Body); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(g.Dir, pendingMeta), meta); err != nil {
		return err
	}
	g.pending = e
	return nil
}

// clearPending forgets the pending snapshot
func (g *Gate) clearPending() error {
	g.pending = nil
	for _, f := range []string{pendingMeta, pendingBody} {
		if err := os.Remove(filepath.Join(g.Dir, f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Fingerprint gives the cluster fingerprint for enrollment, known once a snapshot has passed the contract, the gatekeeper cant read the cluster itself
func (g *Gate) Fingerprint(context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fingerprint == "" {
		return "", errors.New("the cluster fingerprint isn't known until the collector's first snapshot passes the contract")
	}
	return g.fingerprint, nil
}

// Pending gives how many sealed snapshots wait for ingest, none or one, key rotation waits for none
func (g *Gate) Pending() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.pending != nil {
		return 1
	}
	return 0
}

// Locked gives back the lockdown thats stopping the gatekeeper, nil when its forwarding
func (g *Gate) Locked() *Lockdown {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lock == nil || g.lock.Acknowledged {
		return nil
	}
	l := *g.lock
	return &l
}

// Handler serves the collector's port: snapshots in, and the status the readiness probe reads
func (g *Gate) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+PathSnapshots, g.submit)
	mux.HandleFunc("GET "+PathStatus, g.status)
	return mux
}

// Canary serves the port the collector must not be able to reach, it answers anything, so a collector that gets an answer knows its NetworkPolicy isnt enforced
func Canary() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "setdrift-gatekeeper canary: if the collector can read this, its NetworkPolicy isn't enforced\n")
	})
}

// StatusText gives the line the readiness probe prints, which the kubelet puts in a Warning event on the pod while the gatekeeper is locked down
// it names the rule, the object and the field, never a value, and how to acknowledge
func StatusText(l *Lockdown) string {
	if l == nil {
		return "ok: forwarding"
	}
	return fmt.Sprintf("SetDrift gatekeeper lockdown %s: a snapshot broke the contract (%s at %s). No snapshot leaves the cluster until you acknowledge it: "+
		"fix or exclude the object, then helm upgrade with --set gatekeeper.acknowledge=%s", l.ID, l.Rule, l.Where, l.ID)
}

// status answers 200 while forwarding and 503 with the lockdown's text while locked down
func (g *Gate) status(w http.ResponseWriter, _ *http.Request) {
	l := g.Locked()
	if l != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_, _ = io.WriteString(w, StatusText(l)+"\n")
}

// submit takes one snapshot from the collector
func (g *Gate) submit(w http.ResponseWriter, r *http.Request) {
	// one snapshot at a time, each can be hundreds of megabytes decompressed
	if !g.busy.TryLock() {
		answer(w, http.StatusTooManyRequests, sayBusy)
		return
	}
	defer g.busy.Unlock()
	if l := g.Locked(); l != nil {
		w.Header().Set(HeaderLockdown, l.ID)
		answer(w, http.StatusLocked, sayLocked)
		return
	}
	// reading one byte past the limit, so a body over it is a deviation and not a cut-off snapshot
	body, err := io.ReadAll(io.LimitReader(r.Body, contract.MaxCompressed+1))
	if err != nil {
		answer(w, http.StatusServiceUnavailable, sayLater)
		return
	}
	s, v := contract.Check(body, g.Now())
	if v == nil {
		v = g.pin(s.GetClusterFingerprint())
	}
	if v != nil {
		code, say, id := g.deviation(body, s.GetId(), v)
		w.Header().Set(HeaderLockdown, id)
		answer(w, code, say)
		return
	}
	code, say := g.forward(r.Context(), s.GetId(), func(st *agent.State) (*agent.Entry, error) {
		next := st.Sequence + 1
		sealed, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: s.GetClusterFingerprint(), Sequence: next, Previous: st.Previous,
			ClusterID: st.ClusterID, OrgID: st.OrgID})
		if err != nil {
			return nil, err
		}
		sig := snapshot.Sign(st.Key, sealed)
		z, err := snapshot.Compress(sealed)
		if err != nil {
			return nil, err
		}
		return &agent.Entry{ID: s.GetId(), Sequence: next, CapturedAt: s.GetCapturedAt().AsTime(), Signature: sig, Body: z}, nil
	})
	answer(w, code, say)
}

// pin keeps the first cluster fingerprint seen and refuses another, a gatekeeper serves one cluster for its life
func (g *Gate) pin(fp string) *contract.Violation {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fingerprint == "" {
		if err := writeFile(filepath.Join(g.Dir, fingerprintFile), []byte(fp)); err != nil {
			g.Log.Warn("cluster fingerprint not saved", "error", err.Error())
		}
		g.fingerprint = fp
		return nil
	}
	if fp != g.fingerprint {
		return &contract.Violation{Rule: "bad-fingerprint", Where: "cluster_fingerprint is not the cluster this gatekeeper first saw"}
	}
	return nil
}

// deviation locks the gatekeeper down for a violation and gives the answer for the collector
// the one snapshot the customer acknowledged is refused for good instead, so it leaves the collector's buffer and nothing else is held up
func (g *Gate) deviation(body []byte, snapshotID string, v *contract.Violation) (int, string, string) {
	sum := sha256.Sum256(body)
	id := sha256.Sum256(append(sum[:], v.Rule...))
	l := &Lockdown{ID: hex.EncodeToString(id[:4]), Rule: v.Rule, Where: v.Where, At: g.Now().UTC()}
	if contract.IsUUID(snapshotID) {
		l.SnapshotID = snapshotID
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// the id comes from the body and the rule alone, so the acknowledgment still names this snapshot after a restart that lost the record, like on an emptyDir
	if g.Acknowledge == l.ID || (g.lock != nil && g.lock.Acknowledged && g.lock.ID == l.ID) {
		g.refused++
		g.Log.Warn("refused the acknowledged snapshot for good", "lockdown", l.ID, "rule", l.Rule)
		return http.StatusUnprocessableEntity, sayRefused, l.ID
	}
	g.lock = l
	g.lastErr = "lockdown " + l.ID + ": " + l.Rule
	if err := g.saveLock(); err != nil {
		g.Log.Error("lockdown record not saved, the lockdown holds until this pod restarts", "error", err.Error())
	}
	g.Log.Error("locked down, nothing is forwarded", "lockdown", l.ID, "rule", l.Rule, "where", l.Where, "snapshot", l.SnapshotID)
	return http.StatusLocked, sayLocked, l.ID
}

// forward seals a checked snapshot, or takes the sealed one already waiting, and sends it to ingest
// the chain is saved before anything is sent and the sealed bytes are kept until ingest has them, so a retry never uses a second sequence number
func (g *Gate) forward(ctx context.Context, id string, seal func(*agent.State) (*agent.Entry, error)) (int, string) {
	g.mu.Lock()
	st := g.state
	g.mu.Unlock()
	if !g.Uplink.Ready() {
		// enrolling now that a snapshot gave the fingerprint, rather than at the next tick
		if err := g.Uplink.Prepare(ctx, st); err != nil || !g.Uplink.Ready() {
			g.fail("prepare", err)
			return http.StatusServiceUnavailable, sayLater
		}
	}
	g.mu.Lock()
	pending := g.pending
	// a sealed snapshot whose chain save failed is still one ahead of the chain, the save is tried again before anything is sent
	if pending != nil && pending.Sequence == g.state.Sequence+1 {
		if err := g.advance(ctx, pending); err != nil {
			g.mu.Unlock()
			g.fail("save state", err)
			return http.StatusServiceUnavailable, sayLater
		}
	}
	g.mu.Unlock()
	// an older sealed snapshot goes first, its sequence number comes before this one's
	if pending != nil && pending.ID != id {
		if code, say := g.send(ctx, pending); code == http.StatusServiceUnavailable {
			return code, say
		}
		pending = nil
	}
	if pending == nil {
		g.mu.Lock()
		e, err := seal(g.state)
		if err == nil {
			// the sealed bytes are kept first and the chain saved second, a crash between the two is put right by loadPending, so no sequence number is ever skipped or used twice
			if err = g.savePending(e); err == nil {
				err = g.advance(ctx, e)
			}
		}
		g.mu.Unlock()
		if err != nil {
			g.fail("seal", err)
			return http.StatusServiceUnavailable, sayLater
		}
		pending = e
	}
	return g.send(ctx, pending)
}

// send posts one sealed snapshot and turns ingest's outcome into the answer for the collector
func (g *Gate) send(ctx context.Context, e *agent.Entry) (int, string) {
	sctx, cancel := context.WithTimeout(ctx, agent.SendTimeout)
	defer cancel()
	outcome, err := g.Uplink.Send(sctx, *e)
	g.mu.Lock()
	defer g.mu.Unlock()
	switch outcome {
	case agent.Delivered:
		g.lastSend, g.lastErr = g.Now().UTC(), ""
		g.Log.Info("forwarded", "id", e.ID, "sequence", e.Sequence)
		if err := g.clearPending(); err != nil {
			g.Log.Warn("pending snapshot not removed", "error", err.Error())
		}
		return http.StatusOK, sayDelivered
	case agent.Drop:
		g.refused++
		g.failLocked("send", err)
		g.Log.Error("ingest refused it for good", "id", e.ID, "sequence", e.Sequence)
		if err := g.clearPending(); err != nil {
			g.Log.Warn("pending snapshot not removed", "error", err.Error())
		}
		return http.StatusUnprocessableEntity, sayRefused
	}
	g.failLocked("send", err)
	return http.StatusServiceUnavailable, sayLater
}

// Tick renews the certificate when its due and reports the gatekeeper's health, cmd/gatekeeper calls it on a timer
func (g *Gate) Tick(ctx context.Context) {
	g.mu.Lock()
	st := g.state
	g.mu.Unlock()
	// the uplink changes the state under the busy lock only, so a renewal never races a seal
	g.busy.Lock()
	err := g.Uplink.Prepare(ctx, st)
	g.busy.Unlock()
	if err != nil {
		g.fail("prepare", err)
	}
	if err := g.Uplink.ReportHealth(ctx, g.Health()); err != nil {
		g.Log.Warn("health report failed", "error", err.Error())
	}
}

// Health gives the gatekeeper's health for ingest
// while locked down the error is a fixed sentence with the lockdown id and rule code, never the object or the field, which a collector could choose
func (g *Gate) Health() agent.Health {
	g.mu.Lock()
	defer g.mu.Unlock()
	h := agent.Health{AgentVersion: g.Version, LastError: g.lastErr, DroppedSnapshots: g.refused}
	if !g.lastSend.IsZero() {
		h.LastSendAt = g.lastSend.Format(time.RFC3339)
	}
	if g.pending != nil {
		h.BufferSnapshots, h.BufferBytes = 1, int64(len(g.pending.Body))
	}
	if g.lock != nil && !g.lock.Acknowledged {
		h.LastError = "gatekeeper lockdown " + g.lock.ID + ": a snapshot broke the contract (" + g.lock.Rule + "), nothing is forwarded until the customer acknowledges it"
	}
	return h
}

// fail records and logs an error, the gatekeeper carries on
func (g *Gate) fail(what string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failLocked(what, err)
}

// failLocked is fail for a caller holding the lock
// the text can come from ingest, so one with a credential shape is never kept, sent or logged
func (g *Gate) failLocked(what string, err error) {
	text := "failed"
	if err != nil {
		text = err.Error()
	}
	if contract.Detect(text) != "" {
		text = "(an error that looked like it held a credential, left out)"
	}
	g.lastErr = what + ": " + text
	g.Log.Error(what, "error", text)
}

// answer writes a status and one of the fixed phrases
func answer(w http.ResponseWriter, code int, say string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	_, _ = io.WriteString(w, say+"\n")
}

// writeFile writes a file whole: a new one beside it, synced, then renamed over it, so a crash leaves the old or the new, never half
func writeFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
