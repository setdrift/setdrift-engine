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
	"runtime/debug"
	"strconv"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/snapshot/seal"
)

// PathSnapshots is where the collector posts a snapshot, PathSnapshotRequest is where it asks whether ingest wants one, PathStatus is what the readiness probe reads
const (
	PathSnapshots       = "/v1/snapshots"
	PathSnapshotRequest = "/v1/snapshot-request"
	PathStatus          = "/statusz"
)

// requestFor is how long ingest's request for a snapshot waits for the collector to ask, one it doesn't collect by then is dropped
const requestFor = 10 * time.Minute

// how long a snapshot's check may run, and how long the collector is told to wait after a check that didnt finish
// checkFor is past the collector's wait for an answer (gateSendTimeout in internal/agent, 45 minutes), so a check the collector stopped waiting for still finishes, and the collector's next try finds it passed
// a check that read all it may, RuleSlow, reads the same again, so the collector waits long, one that ran past its time can finish on a quieter node, so it waits less
const (
	checkFor  = time.Hour
	slowWait  = time.Hour
	timedWait = 5 * time.Minute
)

// the phrases the gatekeeper answers the collector with, fixed, so nothing ingest said reaches the collector
const (
	sayDelivered = "delivered"
	sayRefused   = "refused for good"
	sayLater     = "not now, try again"
	sayLocked    = "locked down"
	sayBusy      = "checking another snapshot"
	sayStranger  = "not the collector"
	sayRequest   = "snapshot now"
)

// how long the gatekeeper holds off ingest after a send that didnt go through, doubling from the least to the most, jittered
// a Retry-After from ingest holds it off at least that long, up to the uplink's cap
const (
	minBackoff = 5 * time.Second
	maxBackoff = 2 * time.Minute
)

// HeaderLockdown carries the lockdown id on a 423, so the collector's log names it
const HeaderLockdown = "X-SetDrift-Lockdown"

// Uplink is what the gatekeeper forwards through, uplink.Ingest outside tests
type Uplink interface {
	Prepare(ctx context.Context, st *uplink.State) error
	Ready() bool
	Send(ctx context.Context, e uplink.Entry) (uplink.Outcome, error)
	ReportHealth(ctx context.Context, h agentprotocol.Health) (agentprotocol.HealthReply, error)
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
	// Contract is the ContractVersion of the gatekeeper that locked down, missing in records from gatekeeper-v0.1.1
	Contract int `json:"contract,omitempty"`
}

// Gate holds what one gatekeeper run needs, cmd/gatekeeper fills it from its flags
type Gate struct {
	// the key, certificate and chain between runs
	Store uplink.Store
	// where checked snapshots go
	Uplink Uplink
	// Buffer keeps sealed snapshots until ingest has them, the single agent's buffer in its place on the volume,
	// so when the chart's topology changes whichever runs next sends what the other left, in order
	Buffer *uplink.Buffer
	// Auth tells the collector from anything else that reaches the port, a submit it doesnt vouch for is refused before its read
	// nil refuses every submit
	Auth *Verifier
	// Dir keeps the lockdown record and the cluster fingerprint
	Dir string
	// Acknowledge is the lockdown id the customer acknowledged, from the chart's gatekeeper.acknowledge
	Acknowledge string
	Version     string
	Log         *slog.Logger
	// the clock, time.Now outside tests
	Now func() time.Time

	// held while a snapshot is checked and sent, one at a time
	busy sync.Mutex
	// passed is the hash of the last body that passed the check and its snapshot's id, held under busy, so the collector's next try of it, after an answer it didnt wait for, isnt checked again
	// delivered says ingest has it, so a try after an answer the collector didnt get is answered delivered and never sealed and sent twice
	passed struct {
		sum       [sha256.Size]byte
		id        string
		delivered bool
	}

	mu          sync.Mutex
	state       *uplink.State
	fingerprint string
	lock        *Lockdown
	lastSend    time.Time
	lastErr     string
	// cleared says once, in the next health report, that a lockdown an older gatekeeper left was cleared at start
	cleared string
	refused int
	// reached is set once ingest has answered a health report in this run, until then nothing is sealed or sent
	reached bool
	// when ingest last asked for a snapshot the collector hasn't collected yet, zero for none
	wanted time.Time
	// ingest is asked nothing before notBefore, set by a send or enrollment that didnt go through, backoff is the last wait before jitter
	notBefore time.Time
	backoff   time.Duration
	// when a stranger's submit was last logged, and how many were refused since
	strangerAt time.Time
	strangers  int
}

// the files in Dir
const (
	lockFile        = "lockdown.json"
	fingerprintFile = "cluster-fingerprint"
)

// Init loads the state, the lockdown record and the fingerprint, and applies the acknowledgment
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
	if skewed(l) && !l.Acknowledged {
		g.Log.Warn("lockdown cleared, an extra-field lockdown an older gatekeeper left, nothing was forwarded and this contract checks the next snapshot", "lockdown", l.ID, "rule", l.Rule,
			"contract", l.Contract, "running", contract.ContractVersion)
		// said once in health too, where a person looking at the cluster in SetDrift sees it
		g.cleared = fmt.Sprintf("gatekeeper lockdown %s cleared at start: an extra-field lockdown from contract %d, this gatekeeper checks snapshots against contract %d", l.ID, l.Contract, contract.ContractVersion)
		if err := os.Remove(filepath.Join(g.Dir, lockFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			g.Log.Warn("cleared lockdown record not removed, the next start clears it again", "error", errorText(err))
		}
		return nil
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

// skewed says a saved lockdown is an extra-field from an older contract, any field that contract refused, most often one the collector added since
// the running contract checks the next snapshot again, so a field it refuses too locks it down anew
// every other rule, a lockdown from this contract or a newer one, and anything unreadable stay locked, and loadLock keeps an acknowledged one, which refuses its snapshot for good
func skewed(l *Lockdown) bool {
	return l.Rule == "extra-field" && l.Contract >= 0 && l.Contract < contract.ContractVersion
}

// saveLock writes the lockdown record, the caller holds the lock or runs before the server starts
func (g *Gate) saveLock() error {
	b, err := json.Marshal(g.lock)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(g.Dir, lockFile), b)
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

// Pending gives how many sealed snapshots wait for ingest, key rotation waits for none
func (g *Gate) Pending() int {
	n, _, _ := g.Buffer.Stats()
	return n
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
	mux.HandleFunc("POST "+PathSnapshotRequest, g.request)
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
	// checking who sent it before anything else, a stranger learns nothing, not even that the gatekeeper is locked down, and its body is never read
	// so a forged snapshot cant lock the gatekeeper down or reach ingest
	if err := g.authenticate(r); err != nil {
		g.stranger(err)
		answer(w, http.StatusUnauthorized, sayStranger)
		return
	}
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
	// while ingest is held off the body isnt read or checked, the snapshot stays in the collector's buffer and the answer says when to come back
	if g.waiting() > 0 {
		g.later(w)
		return
	}
	body, err := readBody(r)
	// handing the memory a snapshot took back to the node once its answered, the gatekeeper idles until the next one
	defer debug.FreeOSMemory()
	if err != nil {
		g.later(w)
		return
	}
	// checking if this body passed already and is sealed and waiting, if so its sent without checking it again, invoking resend, its defined below
	sum := sha256.Sum256(body)
	if g.passed.sum == sum && g.passed.delivered {
		answer(w, http.StatusOK, sayDelivered)
		return
	}
	if g.passed.sum == sum && g.Buffer.Has(g.passed.id) {
		g.resend(w, r, g.passed.id)
		return
	}
	// the check runs on when the collector stops waiting, up to checkFor, so a slow check finishes once and the collector's next try is answered from passed
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), checkFor)
	defer cancel()
	s, v := contract.Check(ctx, body, g.Now())
	if v == nil {
		v = g.pin(s.GetClusterFingerprint())
	}
	// checking if the check read all it may or ran past its time, if so the snapshot wasnt judged, its asked for again later and the gatekeeper doesnt lock down, invoking unjudged, its defined below
	if v != nil && v.Retry() {
		g.unjudged(w, s.GetId(), v)
		return
	}
	// checking if the prescan found the check would cost more than it may, if so its refused for good, the same snapshot costs the same each time, invoking tooCostly, its defined below
	if v != nil && v.Refuse() {
		g.tooCostly(w, v)
		return
	}
	if v != nil {
		code, say, id := g.deviation(body, s.GetId(), v)
		w.Header().Set(HeaderLockdown, id)
		answer(w, code, say)
		return
	}
	id, at := s.GetId(), s.GetCapturedAt().AsTime()
	g.passed.sum, g.passed.id, g.passed.delivered = sum, id, false
	// sealing it even when the collector stopped waiting, so its next try finds it in the buffer, only the sending stops with the collector's request
	code, say := g.forward(ctx, r.Context(), id, func(st *uplink.State) (*uplink.Entry, error) {
		next := st.Sequence + 1
		sealed, err := seal.Seal(s, seal.Chain{Fingerprint: s.GetClusterFingerprint(), Sequence: next, Previous: st.Previous,
			ClusterID: st.ClusterID, OrgID: st.OrgID})
		// the sealed bytes are all thats needed from here, so the decoded snapshot can go while they're compressed
		s = nil
		if err != nil {
			return nil, err
		}
		sig := seal.Sign(st.Key, sealed)
		z, err := seal.Compress(sealed)
		if err != nil {
			return nil, err
		}
		return &uplink.Entry{ID: id, Sequence: next, CapturedAt: at, Signature: sig, Body: z}, nil
	})
	g.passed.delivered = code == http.StatusOK
	if code == http.StatusServiceUnavailable {
		g.later(w)
		return
	}
	answer(w, code, say)
}

// resend answers a body that passed the check already and waits in the buffer, sending what waits without checking it again
func (g *Gate) resend(w http.ResponseWriter, r *http.Request, id string) {
	g.Log.Info("a snapshot that passed its check already was offered again, sending it without checking it again", "id", id)
	code, say := g.forward(r.Context(), r.Context(), id, func(*uplink.State) (*uplink.Entry, error) {
		return nil, errors.New("a snapshot that passed its check left the buffer before it was sent")
	})
	g.passed.delivered = code == http.StatusOK
	if code == http.StatusServiceUnavailable {
		g.later(w)
		return
	}
	answer(w, code, say)
}

// unjudged answers a snapshot whose check didnt finish, read all it may or ran past its time, with try again later, a Retry-After and a last error health reports, so SetDrift shows why no snapshot arrives
func (g *Gate) unjudged(w http.ResponseWriter, id string, v *contract.Violation) {
	wait := timedWait
	if v.Rule == contract.RuleSlow {
		wait = slowWait
	}
	g.mu.Lock()
	g.lastErr = "snapshot " + shownID(id) + " not checked: " + v.Rule + ", the collector sends it again in " + wait.String()
	g.mu.Unlock()
	g.Log.Warn("a snapshot's check didn't finish, it wasn't forwarded and the collector sends it again later", "rule", v.Rule, "snapshot", shownID(id), "retry", wait.String())
	w.Header().Set("Retry-After", strconv.Itoa(int(max(wait, g.waiting()).Round(time.Second)/time.Second)))
	answer(w, http.StatusServiceUnavailable, sayLater)
}

// tooCostly refuses for good a snapshot the prescan found would cost its check more than it may, and says why in a last error health reports, the place stays in the cluster's log
// its not a lockdown, nothing was found in it, and the collector drops it, so the snapshots after it, without the costly value, go through
func (g *Gate) tooCostly(w http.ResponseWriter, v *contract.Violation) {
	g.mu.Lock()
	g.refused++
	g.lastErr = "snapshot refused before its check: " + v.Rule + ", " + v.Reason() + ". The gatekeeper's log names the value's object and field"
	g.mu.Unlock()
	g.Log.Error("refused a snapshot before its check, it would cost more than a check may, fix or exclude the value", "rule", v.Rule, "where", v.Where)
	answer(w, http.StatusUnprocessableEntity, sayRefused)
}

// shownID gives back a snapshot's id for a log line or health, or "unknown" when its not a UUID
func shownID(id string) string {
	if !contract.IsUUID(id) {
		return "unknown"
	}
	return id
}

// request tells the collector whether ingest asked for a snapshot, and clears the request, so it's taken once
// it answers 200 with a fixed phrase when it did and 204 when it didn't, and nothing while locked down, when no snapshot would leave the cluster
// the collector learns only yes or no, nothing ingest said reaches it
func (g *Gate) request(w http.ResponseWriter, r *http.Request) {
	if err := g.authenticate(r); err != nil {
		g.stranger(err)
		answer(w, http.StatusUnauthorized, sayStranger)
		return
	}
	g.mu.Lock()
	at := g.wanted
	locked := g.lock != nil && !g.lock.Acknowledged
	if !locked {
		g.wanted = time.Time{}
	}
	g.mu.Unlock()
	if locked || at.IsZero() || g.Now().Sub(at) > requestFor {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	g.Log.Info("passed ingest's request for a snapshot to the collector")
	answer(w, http.StatusOK, sayRequest)
}

// waiting gives how long ingest is still held off, zero when it can be asked now
func (g *Gate) waiting() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(g.notBefore.Sub(g.Now()), 0)
}

// later answers "try again", with a Retry-After in whole seconds, rounded up, while ingest is held off, so the collector waits as long as the gatekeeper does
func (g *Gate) later(w http.ResponseWriter) {
	if wait := g.waiting(); wait > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
	}
	answer(w, http.StatusServiceUnavailable, sayLater)
}

// holdLocked holds off ingest after a send or enrollment that didnt go through, for the backoff doubled and jittered, and at least as long as ingest asked
// the caller holds the lock
func (g *Gate) holdLocked(err error) {
	g.backoff = min(max(g.backoff*2, minBackoff), maxBackoff)
	wait := uplink.Wait(err, g.backoff)
	g.notBefore = g.Now().Add(wait)
	g.Log.Info("holding off ingest", "wait", wait.Round(time.Second).String())
}

// authenticate tells if a submit carries the collector's token
func (g *Gate) authenticate(r *http.Request) error {
	if g.Auth == nil {
		return errors.New("the gatekeeper has no signing keys to check the collector with")
	}
	return g.Auth.Verify(r.Header.Get("Authorization"))
}

// stranger records a submit that wasnt the collector's, the reason is one of the verifier's fixed texts, never a part of the token
// its logged at most once a minute with the count since, so a flood of them cant fill the log
func (g *Gate) stranger(why error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.strangers++
	g.lastErr = "submit refused: " + errorText(why)
	if now := g.Now(); now.Sub(g.strangerAt) >= time.Minute {
		g.Log.Warn("a submit that isn't the collector's was refused, nothing was read or forwarded", "reason", errorText(why), "refused", g.strangers)
		g.strangerAt, g.strangers = now, 0
	}
}

// pin keeps the first cluster fingerprint seen and refuses another, a gatekeeper serves one cluster for its life
func (g *Gate) pin(fp string) *contract.Violation {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fingerprint == "" {
		if err := writeFile(filepath.Join(g.Dir, fingerprintFile), []byte(fp)); err != nil {
			g.Log.Warn("cluster fingerprint not saved", "error", errorText(err))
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
	l := &Lockdown{ID: hex.EncodeToString(id[:4]), Rule: v.Rule, Where: v.Where, At: g.Now().UTC(), Contract: contract.ContractVersion}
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
		g.Log.Error("lockdown record not saved, the lockdown holds until this pod restarts", "error", errorText(err))
	}
	g.Log.Error("locked down, nothing is forwarded", "lockdown", l.ID, "rule", l.Rule, "where", l.Where, "snapshot", l.SnapshotID)
	return http.StatusLocked, sayLocked, l.ID
}

// forward seals a checked snapshot, unless its sealed bytes are waiting already, and sends everything thats waiting, oldest first
// the chain is saved before the sealed bytes are kept, as the single agent does, so a failed save never sends two snapshots with one sequence number
// ctx is for enrolling and sealing, send for sending, so a snapshot that passed is sealed even when the collector stopped waiting, and only the sending stops with its request
func (g *Gate) forward(ctx, send context.Context, id string, seal func(*uplink.State) (*uplink.Entry, error)) (int, string) {
	g.mu.Lock()
	st := g.state
	g.mu.Unlock()
	// preparing at every send, so a certificate ingest refused is renewed now rather than at the next tick, its nothing while the certificate is fine
	// it enrolls now that a snapshot gave the fingerprint, a snapshot sealed before enrollment couldnt name its cluster
	if err := g.Uplink.Prepare(ctx, st); !g.Uplink.Ready() {
		g.mu.Lock()
		g.failLocked("prepare", err)
		g.holdLocked(err)
		g.mu.Unlock()
		return http.StatusServiceUnavailable, sayLater
	} else if err != nil {
		g.fail("prepare", err)
	}
	// sealing nothing until ingest has answered once, so after a restart the link is proven before a snapshot goes out
	g.mu.Lock()
	reached := g.reached
	g.mu.Unlock()
	if !reached {
		if _, err := g.report(ctx); err != nil {
			g.mu.Lock()
			g.holdLocked(err)
			g.mu.Unlock()
			return http.StatusServiceUnavailable, sayLater
		}
	}
	// a snapshot the collector offers again after a "try again" is sealed once, its bytes are in the buffer
	if !g.Buffer.Has(id) {
		g.mu.Lock()
		e, err := seal(g.state)
		if err == nil {
			next := *g.state
			next.Sequence, next.Previous = e.Sequence, e.Signature.SHA256
			if err = g.Store.Save(ctx, &next); err == nil {
				*g.state = next
				err = g.Buffer.Add(*e, g.Now())
			}
		}
		g.mu.Unlock()
		if err != nil {
			g.fail("seal", err)
			return http.StatusServiceUnavailable, sayLater
		}
	}
	return g.drain(send, id)
}

// drain sends the buffered snapshots oldest first and gives the answer for the one the collector just posted
// it stops at the first one ingest cant take now and holds ingest off, the collector tries again when told and nothing is sealed twice
func (g *Gate) drain(ctx context.Context, id string) (int, string) {
	g.Buffer.Trim(g.Now())
	// refused unless its seen delivered: one the buffer dropped for its age or size will never reach ingest
	code, say := http.StatusUnprocessableEntity, sayRefused
	for ctx.Err() == nil {
		e, ok, err := g.Buffer.Oldest()
		if err != nil {
			g.fail("buffer", err)
			if !ok {
				return http.StatusServiceUnavailable, sayLater
			}
			g.Buffer.SetAside(e.ID, err)
			continue
		}
		if !ok {
			return code, say
		}
		sctx, cancel := context.WithTimeout(ctx, uplink.SendTimeout)
		outcome, err := g.Uplink.Send(sctx, e)
		cancel()
		g.mu.Lock()
		switch outcome {
		case uplink.Delivered:
			g.Buffer.Done(e.ID)
			g.lastSend, g.lastErr = g.Now().UTC(), ""
			g.backoff, g.notBefore = 0, time.Time{}
			g.Log.Info("forwarded", "id", e.ID, "sequence", e.Sequence)
			if e.ID == id {
				code, say = http.StatusOK, sayDelivered
			}
		case uplink.Drop:
			g.Buffer.Done(e.ID)
			g.refused++
			g.failLocked("send", err)
			g.Log.Error("ingest refused it for good", "id", e.ID, "sequence", e.Sequence)
		default:
			// ingest is asked nothing more until the wait is over, the snapshot stays in the buffer
			g.failLocked("send", err)
			g.holdLocked(err)
			g.mu.Unlock()
			return http.StatusServiceUnavailable, sayLater
		}
		g.mu.Unlock()
	}
	return http.StatusServiceUnavailable, sayLater
}

// Tick renews the certificate when its due and reports the gatekeeper's health, cmd/gatekeeper calls it on a timer
func (g *Gate) Tick(ctx context.Context) {
	// the uplink changes the state under the busy lock only, so a renewal never races a seal
	g.busy.Lock()
	g.prepare(ctx)
	g.busy.Unlock()
	said, err := g.report(ctx)
	if err != nil {
		return
	}
	// the cleared note is said once a tick has carried it, so a report made while starting or submitting never drops it
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cleared != "" && said == g.cleared {
		g.cleared = ""
	}
}

// report sends the gatekeeper's health to ingest and takes what ingest asks in its answer
// it gives back the error text the report carried, and why ingest didnt take it, nil when it did
func (g *Gate) report(ctx context.Context) (string, error) {
	// an uplink that isnt ready sends nothing and gives no error, which proves nothing
	ready := g.Uplink.Ready()
	h := g.Health()
	reply, err := g.Uplink.ReportHealth(ctx, h)
	if err != nil {
		g.Log.Warn("health report failed", "error", errorText(err))
		return h.LastError, err
	}
	g.mu.Lock()
	if ready {
		g.reached = true
	}
	g.mu.Unlock()
	if reply.SnapshotNow {
		// the gatekeeper can't read the cluster, so the request waits for the collector to ask for it
		g.mu.Lock()
		g.wanted = g.Now()
		g.mu.Unlock()
		g.Log.Info("ingest asked for a snapshot, waiting for the collector to ask")
	}
	if !ready {
		return h.LastError, errNotEnrolled
	}
	return h.LastError, nil
}

// errNotEnrolled says a report that sent nothing, which proves nothing
var errNotEnrolled = errors.New("not enrolled yet")

// prepare enrolls, renews or rotates when its due
// before the collector's first snapshot theres no cluster fingerprint to enroll with, so theres nothing to do yet and nothing wrong
func (g *Gate) prepare(ctx context.Context) {
	g.mu.Lock()
	st, known := g.state, g.fingerprint != ""
	g.mu.Unlock()
	if !known && !g.Uplink.Ready() && len(st.Cert) == 0 {
		g.Log.Info("waiting for the collector's first snapshot before enrolling")
		return
	}
	if err := g.Uplink.Prepare(ctx, st); err != nil {
		g.fail("prepare", err)
	}
}

// Health gives the gatekeeper's health for ingest
// while locked down the error is a fixed sentence with the lockdown id and rule code, never the object or the field, which a collector could choose
func (g *Gate) Health() agentprotocol.Health {
	n, bytes, dropped := g.Buffer.Stats()
	g.mu.Lock()
	defer g.mu.Unlock()
	h := agentprotocol.Health{AgentVersion: g.Version, BufferSnapshots: n, BufferBytes: bytes, LastError: g.lastErr, DroppedSnapshots: dropped + g.refused,
		Topology: agentprotocol.TopologySplit, SnapshotOnRequest: true}
	if !g.lastSend.IsZero() {
		h.LastSendAt = g.lastSend.Format(time.RFC3339)
	}
	if h.LastError == "" {
		h.LastError = g.cleared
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
func (g *Gate) failLocked(what string, err error) {
	text := "failed"
	if err != nil {
		text = errorText(err)
	}
	g.lastErr = what + ": " + text
	g.Log.Error(what, "error", text)
}

// errorText gives an error's text for a log line or health
// the text can come from ingest, like a header line it sent, so what it sent is cut out first, whatever its shape, then one with a credential shape is never kept, sent or logged
func errorText(err error) string {
	// invoking errclass.Replace first, so a Go error from the network is its class and host alone, its defined in internal/errclass/errclass.go, the gatekeeper imports no Kubernetes client
	text := uplink.CutQuoted(errclass.Replace(err, errclass.Network))
	// invoking uplink.TokenLike too, so a token of a shape the contract doesnt know is left out, its defined in internal/uplink/tokenlike.go
	if contract.Detect(text) != "" || uplink.TokenLike(text) {
		return "(an error that looked like it held a credential, left out)"
	}
	return text
}

// readBody reads a posted snapshot and one byte past the limit, so a body over it is a deviation and not a cut-off snapshot
// into a buffer sized from the Content-Length the collector sends, which never grows past the limit whatever the length says
func readBody(r *http.Request) ([]byte, error) {
	size := 0
	if r.ContentLength > 0 && r.ContentLength <= contract.MaxCompressed+1 {
		size = int(r.ContentLength)
	}
	return contract.ReadLimited(r.Body, size, contract.MaxCompressed)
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
