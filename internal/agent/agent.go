// Package agent runs inside a cluster, captures it on change and on a timer, signs each snapshot and sends it to one destination through a bounded buffer
// a snapshot after a change is sent only when one of the manifests export writes changed, so the platform's own churn, like AKS reinstalling its add-ons, sends nothing
// it reads every object but Secrets, which it has no permission on, and the pipeline removes secret-like values right after collect, as the CLI does
// it checks its own permissions on start and before every capture, and stops when it finds more than reads
package agent

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/gatekeeper/contract"
	"setdrift.io/setdrift-engine/internal/rolesync"
	"setdrift.io/setdrift-engine/internal/uplink"
	"setdrift.io/setdrift-engine/pkg/agentprotocol"
	"setdrift.io/setdrift-engine/pkg/collect"
	"setdrift.io/setdrift-engine/pkg/emit/exportset"
	"setdrift.io/setdrift-engine/pkg/redact"
	"setdrift.io/setdrift-engine/pkg/snapshot"
	snapshotv1alpha1 "setdrift.io/setdrift-engine/pkg/snapshot/v1alpha1"
)

// Preparer is a destination that needs the agent's state before it can send, like ingest, which enrolls and renews
type Preparer interface {
	// Prepare takes the state and gets the destination ready, saving what changes, like a new certificate
	Prepare(ctx context.Context, st *State) error
}

// Readier is a destination that can be not ready yet, like ingest before enrollment, the agent takes no snapshot until it is
// a snapshot taken before enrollment couldnt name its cluster
type Readier interface {
	Ready() bool
}

// HealthReporter is a destination that takes the agent's health, like ingest, and may ask for a snapshot in its answer
type HealthReporter interface {
	ReportHealth(ctx context.Context, h Health) (HealthReply, error)
}

// SnapshotRequester is a destination that passes on ingest's request for a snapshot, like the gatekeeper for its collector
type SnapshotRequester interface {
	// SnapshotRequested tells if ingest asked for a snapshot since the last call
	SnapshotRequested(ctx context.Context) (bool, error)
}

// Health is what the agent reports about itself, the body of ingest's /v1/health
type Health = agentprotocol.Health

// HealthReply is ingest's answer to a health report
type HealthReply = agentprotocol.HealthReply

// minRequestGap is the least time between two snapshots taken because ingest asked, whatever it asks
// ingest allows one request per cluster every few minutes, this keeps a broken or hostile answer from making the agent read the cluster in a loop
const minRequestGap = time.Minute

// closeCall is how soon after a sent watch or start snapshot a timer snapshot is skipped, the cluster was just read and sent
const closeCall = 2 * time.Minute

// requestEvery is how often a collector asks the gatekeeper whether ingest wants a snapshot, a call that stays inside the cluster, a variable for tests
var requestEvery = 15 * time.Second

// Agent holds what one agent run needs, cmd/agent fills it from its flags
type Agent struct {
	// reads the cluster into a snapshot
	Capturer *Capturer
	// the key and chain between runs
	Store Store
	// keeps snapshots until the destination takes them
	Buffer *Buffer
	// where snapshots go
	Dest Destination
	// gets a value on each change, nil means the timer alone
	Changes <-chan struct{}
	// ChangeCapture finds hand edits to GitOps-owned objects, its counts are served on /metrics, nil when change capture is off
	ChangeCapture *Detector
	// SelfCheck checks the agent's own permissions on start and before every capture, nil skips it
	SelfCheck *SelfCheck
	// RBACMode is how the chart chose the custom resource groups it grants, RBACLookup, RBACRendered or RBACOff, the RBAC_GROUPS it sets; empty is an older chart's
	RBACMode string
	// ExtraResources are the resources rbac.extraApiResources opts in, the RBAC_EXTRA_RESOURCES the chart sets, which the fix command keeps
	ExtraResources []APIResource
	// ExtraResourcesKnown is true when the chart set RBAC_EXTRA_RESOURCES, so each snapshot records ExtraResources, even an empty list, as the opt-ins
	ExtraResourcesKnown bool
	// Builtins gives back the built-in types the role syncer's CRD check takes a CRD's subtree out for, as it reads them from /openapi/v3, nil when they can't be read;
	// nil Builtins checks every CRD strictly, as the syncer does when it can't read them
	Builtins func() *rolesync.Builtins
	// SyncMinute is the minute past each hour, UTC, the role syncer runs, the ROLE_SYNC_MINUTE the chart sets, nil when it's not known
	SyncMinute *int
	// Refresh is called before every snapshot, to read and watch types added since, nil skips it
	Refresh func(ctx context.Context)
	// how long the cluster must be quiet after a change before a snapshot
	Settle time.Duration
	// how often a full snapshot is taken whatever changed, at a fixed offset inside the interval per cluster, see timerOffset
	Interval time.Duration
	// how often health is reported
	HealthInterval time.Duration
	// the agent's version
	Version string
	Log     *slog.Logger
	// the clock, time.Now outside tests
	Now func() time.Time
	// Collector is true when the agent sends to a gatekeeper, which seals each snapshot again in the chain ingest sees
	// the collector's own chain is kept in memory and starts at 1 in each new pod, so its log names it collector_sequence
	Collector bool

	mu sync.Mutex
	// the state as loaded, updated with each snapshot
	state *State
	// the user hash of the last snapshot the destination took, so an unchanged cluster sends nothing until the timer
	// it moves only when the drain hands a snapshot over or the destination refuses one for good, a failed seal or a send to retry leaves it as it was
	lastContent string
	// the snapshots buffered and not yet handed over, oldest first, with their user hash and trigger
	pending []pendingSnapshot
	// when the last watch or start snapshot the destination took was captured, a timer snapshot right after it is skipped
	lastCloseCall time.Time
	// when the timer last took a snapshot, a second one within closeCall is skipped
	lastTimer time.Time
	// the cluster fingerprint once read, it never changes for a cluster's life
	fingerprint string
	// health counters
	lastSnapshot, lastSend time.Time
	lastErr                string
	rejected               int
	// when the last snapshot ingest asked for was taken
	lastRequest time.Time
	// the last self-check's outcome, nil before the first
	permissions *Permissions
	// what the last self-check found for the findings besides the groups: the groups its rules grant, and the aggregated APIs
	unread unreadState
	// when the next send may be tried, after a failure
	nextTry time.Time
	backoff time.Duration
}

// pendingSnapshot is a buffered snapshot's user hash and trigger, kept until the drain hands it over
type pendingSnapshot struct {
	id, content, trigger string
}

// the bounds of the wait after a failed send, which doubles from one to the other, each wait jittered to between half and all of it
const (
	minBackoff = 5 * time.Second
	maxBackoff = 2 * time.Minute
)

// Init loads the state, makes the key on first run and prepares the destination
// a destination that cant be prepared yet, like ingest while its down, is tried again at each health interval, it doesnt stop the agent
func (a *Agent) Init(ctx context.Context) error {
	if a.Now == nil {
		a.Now = time.Now
	}
	st, err := a.Store.Load(ctx, a.Now())
	if err != nil {
		return err
	}
	a.state = st
	if p, ok := a.Dest.(Preparer); ok {
		if err := p.Prepare(ctx, st); err != nil {
			a.fail("prepare", err)
		}
	}
	return nil
}

// Run takes a snapshot now and then on every settled change and every Interval, and sends them, until ctx ends
func (a *Agent) Run(ctx context.Context) error {
	if a.state == nil {
		if err := a.Init(ctx); err != nil {
			return err
		}
	}
	st := &settle{quiet: a.Settle, maxWait: 5 * a.Settle}
	send := time.NewTicker(minBackoff)
	defer send.Stop()
	healthEvery := a.HealthInterval
	if healthEvery <= 0 {
		healthEvery = time.Minute
	}
	health := time.NewTicker(healthEvery)
	defer health.Stop()
	settled := time.NewTimer(time.Hour)
	settled.Stop()
	// a collector asks the gatekeeper, the only way ingest's request reaches it
	var asked <-chan time.Time
	if _, ok := a.Dest.(SnapshotRequester); ok {
		t := time.NewTicker(requestEvery)
		defer t.Stop()
		asked = t.C
	}

	// invoking start to check permissions and take the first snapshot, it's defined below
	if err := a.start(ctx); err != nil {
		return err
	}
	// invoking nextFull for the wait until the first timer snapshot, after start so the fingerprint is usually read already, its defined below
	slots := &timerSlots{}
	full := time.NewTimer(a.nextFull(ctx, slots))
	defer full.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-a.Changes:
			st.change(a.Now())
			at, _ := st.due()
			settled.Reset(max(at.Sub(a.Now()), 0))
		case <-settled.C:
			// a change may have come in since the timer was set, so its checked again
			if at, ok := st.due(); ok && a.Now().Before(at) {
				settled.Reset(at.Sub(a.Now()))
				continue
			}
			st.reset()
			a.refresh(ctx)
			if err := a.capture(ctx, triggerWatch); err != nil {
				return err
			}
		case <-full.C:
			full.Reset(a.nextFull(ctx, slots))
			// invoking timer to take the timer snapshot unless one was just sent, its defined below
			if err := a.timer(ctx, st); err != nil {
				return err
			}
		case <-asked:
			// invoking askGatekeeper to take a snapshot ingest asked for, it's defined below
			if err := a.askGatekeeper(ctx); err != nil {
				return err
			}
		case <-send.C:
			a.Drain(ctx)
		case <-health.C:
			// invoking healthTick to prepare the destination and report health, it's defined below
			if err := a.healthTick(ctx); err != nil {
				return err
			}
		}
	}
}

// start checks the agent's permissions before it reads anything, takes the first full snapshot and reports health, so Run's loop starts from a sent snapshot
// the check is skipped when the caller just did it, a check that can't run stops the agent too, the pod restarts and tries again
func (a *Agent) start(ctx context.Context) error {
	a.mu.Lock()
	checked := a.permissions != nil
	a.mu.Unlock()
	// checking if the permissions were already checked, if not checking them now
	if !checked {
		if err := a.CheckPermissions(ctx); err != nil {
			return err
		}
	}
	a.snapshot(ctx, triggerStart)
	a.Drain(ctx)
	// checking if the health report brought back a snapshot request, if so taking it
	if a.reportHealth(ctx) {
		return a.requested(ctx)
	}
	return nil
}

// timerSlots is where Run's timer snapshots fall, the cluster's offset and the slot the timer was last set for
type timerSlots struct {
	offset time.Duration
	// set once the offset comes from the fingerprint, until then the start time's place stands in
	known bool
	// the slot the timer was last set for, the one that fired when nextFull is called from Run's timer case
	next time.Time
}

// nextFull takes the timer's slots and gives back how long until the next timer snapshot, and moves the slots to it
// until the fingerprint is read the offset is the start time's, and each call reads it again, so the first timer snapshot after its read moves to the cluster's offset
// the next slot is strictly after the one that fired, the timer waits on the monotonic clock and a.Now is the wall clock, so a slewed clock can fire it a little before its slot
func (a *Agent) nextFull(ctx context.Context, ts *timerSlots) time.Duration {
	// checking if the offset doesnt come from the fingerprint yet, if so its worked out again, invoking timerOffset, its defined below
	if !ts.known {
		offset, known := a.timerOffset(ctx)
		// checking if its the first call or the fingerprint is known now, a later call without it keeps the start time's offset
		if ts.next.IsZero() || known {
			ts.offset, ts.known = offset, known
		}
	}
	now := a.Now()
	from := now
	// checking if the slot that fired is still ahead by the wall clock, if so the next one is counted from it
	if ts.next.After(from) {
		from = ts.next
	}
	ts.next = nextTimer(from, a.Interval, ts.offset)
	return max(ts.next.Sub(now), 0)
}

// timerOffset gives back where in each interval this cluster's timer snapshots fall, a hash of the kube-system namespace's UID, the cluster's fingerprint
// a fleet installed at once spreads across the interval, and each cluster keeps its place across restarts and upgrades, the way Prometheus spreads scrapes
// when the fingerprint cant be read the agent's start time stands in, and the fingerprint is read again before the first snapshot that needs it
func (a *Agent) timerOffset(ctx context.Context) (time.Duration, bool) {
	a.mu.Lock()
	fp := a.fingerprint
	a.mu.Unlock()
	// checking if the fingerprint was not read yet, if so its read now
	if fp == "" {
		if got, err := a.Capturer.Fingerprint(ctx); err == nil && got != "" {
			fp = got
			a.mu.Lock()
			a.fingerprint = got
			a.mu.Unlock()
		}
	}
	// invoking clusterOffset for the place the identity or the start time gives, its defined below
	return clusterOffset(fp, a.Now(), a.Interval), fp != ""
}

// clusterOffset takes the cluster's identity, the start time and the interval and gives back the timer's offset inside the interval
// without an identity the start time's own place in the interval is used, so the first timer snapshot comes one interval after the start
func clusterOffset(identity string, start time.Time, interval time.Duration) time.Duration {
	if interval <= 0 {
		return 0
	}
	// checking if theres no identity, if so the start time's place in the interval stands in, counted as nextTimer counts, from Go's zero time
	if identity == "" {
		return start.Sub(start.Truncate(interval))
	}
	// invoking IdentityOffset for the offset in whole seconds, which the chart works out the same way for the role syncer's minute, its defined below
	return IdentityOffset(identity, interval)
}

// IdentityOffset gives back a cluster's place in the interval from its identity, in whole seconds: the first 8 hex digits of the identity's SHA-256,
// as a number, modulo the interval's seconds; the chart's setdrift-agent.syncMinute works out the same from the kube-system namespace's UID,
// so the role syncer runs a few minutes before this cluster's timer snapshot
func IdentityOffset(identity string, interval time.Duration) time.Duration {
	secs := uint64(interval / time.Second)
	if secs == 0 {
		return 0
	}
	sum := sha256.Sum256([]byte(identity))
	return time.Duration(uint64(binary.BigEndian.Uint32(sum[:4]))%secs) * time.Second
}

// nextTimer takes the time now, the interval and the cluster's offset and gives back the next timer snapshot's time, the first one after now at the offset
// with an hour and an offset of 17m23s thats 13:17:23, 14:17:23 and so on, the same every hour whenever the agent started
func nextTimer(now time.Time, interval, offset time.Duration) time.Time {
	if interval <= 0 {
		return now
	}
	// the start of the interval now is in, as Truncate counts intervals from Go's zero time, January 1 of year 1 UTC, and the offset inside it
	// an hour divides the time since then evenly, so with an hour its the top of the hour
	at := now.Truncate(interval).Add(offset)
	// checking if that time is now or already past, if so its the next interval's
	if !at.After(now) {
		at = at.Add(interval)
	}
	return at
}

// timer takes the timer snapshot, always sent, unless a watch or start snapshot captured in the last closeCall was handed over already, or a timer snapshot was taken in it
func (a *Agent) timer(ctx context.Context, st *settle) error {
	now := a.Now()
	a.mu.Lock()
	recent := !a.lastCloseCall.IsZero() && now.Sub(a.lastCloseCall) < closeCall
	// a timer snapshot just taken is checked too, the wall clock can move under the timer, and the offset moves once the fingerprint is read
	recent = recent || (!a.lastTimer.IsZero() && now.Sub(a.lastTimer) < closeCall && now.Sub(a.lastTimer) > -closeCall)
	if !recent {
		a.lastTimer = now
	}
	a.mu.Unlock()
	// checking if a snapshot was just sent, if so this one would say the same, the next interval runs as always
	if recent {
		a.Log.Info("timer snapshot skipped, one was sent less than 2 minutes ago")
		return nil
	}
	a.refresh(ctx)
	st.reset()
	return a.capture(ctx, triggerTimer)
}

// askGatekeeper asks the gatekeeper whether ingest wants a snapshot and takes one if so
// a failed ask is logged and waits for the next tick, it doesnt stop the agent
func (a *Agent) askGatekeeper(ctx context.Context) error {
	want, err := a.Dest.(SnapshotRequester).SnapshotRequested(ctx)
	if err != nil {
		a.Log.Warn("couldn't ask the gatekeeper for snapshot requests", "error", errorText(err))
	}
	if want {
		return a.requested(ctx)
	}
	return nil
}

// healthTick prepares the destination again and reports health, taking a snapshot when either calls for one
func (a *Agent) healthTick(ctx context.Context) error {
	if p, ok := a.Dest.(Preparer); ok {
		a.mu.Lock()
		s := a.state
		a.mu.Unlock()
		// renewing happens here, Prepare does nothing while the certificate is fresh
		ready := true
		if r, ok := a.Dest.(Readier); ok {
			ready = r.Ready()
		}
		if err := p.Prepare(ctx, s); err != nil {
			a.fail("prepare", err)
		} else if !ready {
			// enrolled just now, so the first snapshot is taken now, not at the next interval
			if err := a.capture(ctx, triggerTimer); err != nil {
				return err
			}
		}
	}
	// checking if the health report brought back a snapshot request, if so taking it
	if a.reportHealth(ctx) {
		return a.requested(ctx)
	}
	return nil
}

// what started a snapshot, as its log line says
// only a watch's snapshot is skipped when the user hash didnt change, the others are always sent
const (
	triggerWatch   = "watch"
	triggerTimer   = "timer"
	triggerStart   = "start"
	triggerRequest = "request"
)

// requested takes the snapshot ingest asked for, a full one, so it's kept even when nothing changed, like after a sync that only changed who wrote an object
// it's read-only, signed and chained like every other, and at most one is taken every minRequestGap
func (a *Agent) requested(ctx context.Context) error {
	now := a.Now()
	a.mu.Lock()
	recent := !a.lastRequest.IsZero() && now.Sub(a.lastRequest) < minRequestGap
	if !recent {
		a.lastRequest = now
	}
	a.mu.Unlock()
	if recent {
		a.Log.Info("snapshot request skipped, one was taken less than a minute ago")
		return nil
	}
	a.refresh(ctx)
	return a.capture(ctx, triggerRequest)
}

// capture checks the agent's permissions, then takes a snapshot and sends what's buffered
// excess permissions end the run, a check that couldn't run skips this snapshot, since the API server it asks is the one a capture reads
func (a *Agent) capture(ctx context.Context, trigger string) error {
	err := a.CheckPermissions(ctx)
	var refusal *ExcessPermissionError
	if errors.As(err, &refusal) {
		return err
	}
	if err != nil {
		a.fail("self-check", err)
		a.Log.Warn("snapshot skipped until the agent can check its permissions")
		return nil
	}
	a.snapshot(ctx, trigger)
	a.Drain(ctx)
	return nil
}

// refresh calls Refresh when theres one
func (a *Agent) refresh(ctx context.Context) {
	if a.Refresh != nil {
		a.Refresh(ctx)
	}
}

// Snapshot captures the cluster, seals, signs and buffers the snapshot
// a snapshot after a change is skipped when no object changed, a full one is always kept, it shows the agent is alive
func (a *Agent) Snapshot(ctx context.Context, full bool) {
	trigger := triggerWatch
	if full {
		trigger = triggerTimer
	}
	a.snapshot(ctx, trigger)
}

// snapshot is Snapshot for a trigger, only a watch's snapshot is skipped when no object export writes changed
func (a *Agent) snapshot(ctx context.Context, trigger string) {
	full := trigger != triggerWatch
	if r, ok := a.Dest.(Readier); ok && !r.Ready() {
		a.Log.Info("no snapshot until the destination is ready", "destination", a.Dest.Name())
		return
	}
	now := a.Now().UTC()
	s, err := a.Capturer.Capture(ctx, now)
	if err != nil {
		a.fail("capture", err)
		return
	}
	// blanking what the customer reported as secrets before anything is hashed or sealed, reported.go
	a.blankReported(ctx, s)
	// naming in one finding every API group the agent can't read, with the command that grants them, its defined in unread.go
	a.mu.Lock()
	st := a.unread
	st.checked = unreadOf(a.permissions)
	a.mu.Unlock()
	named := healthUnread(a.unreadFinding(s, st))
	// invoking policyFinding for the admission policy that bounds the role syncer, its defined in unread.go
	a.policyFinding(s, st)
	a.syncerFinding(s, st)
	a.accessFinding(s, st)
	// invoking optedIn to record rbac.extraApiResources, so a fix command made from the snapshot can keep it, its defined in unread.go
	a.optedIn(s)
	// the health report names what the findings do, the capture's listed types left out
	a.mu.Lock()
	if a.permissions != nil && !slices.EqualFunc(a.permissions.Unread, named, sameUnread) {
		p := *a.permissions
		p.Unread = named
		a.permissions = &p
	}
	a.mu.Unlock()
	// invoking userHash to hash only the manifests export writes, its defined below
	content := userHash(s)
	a.mu.Lock()
	defer a.mu.Unlock()
	// checking if its a watch's snapshot and the user hash is the one last sent or waiting to be, if so theres nothing to send
	if !full && content == a.latestContentLocked() {
		a.Log.Info("no change to send", "trigger", "watch")
		return
	}
	// checking, when the gatekeeper is the destination, if it would refuse the snapshot before its check, if so its not sent, its content is the baseline so the same content isnt tried again, and health says why, invoking Prescan, its defined in internal/gatekeeper/contract
	if _, ok := a.Dest.(*Gate); ok {
		if v := contract.Prescan(s); v != nil {
			a.lastContent = content
			a.rejected++
			a.failLocked("snapshot not sent, the gatekeeper would refuse it before its check", errors.New(v.Rule+", "+v.Reason()))
			a.Log.Error("fix or exclude the value", "where", v.Where)
			return
		}
	}
	// reading the fingerprint until it has been read once, a snapshot without it is skipped rather than signed for good without its cluster
	if a.fingerprint == "" {
		fp, err := a.Capturer.Fingerprint(ctx)
		if err != nil {
			a.failLocked("fingerprint", err)
			a.Log.Warn("snapshot skipped until the cluster fingerprint can be read")
			return
		}
		a.fingerprint = fp
	}
	fp := a.fingerprint
	next := *a.state
	next.Sequence++
	body, err := snapshot.Seal(s, snapshot.Chain{Fingerprint: fp, Sequence: next.Sequence, Previous: a.state.Previous,
		ClusterID: a.state.ClusterID, OrgID: a.state.OrgID})
	if err != nil {
		a.failLocked("seal", err)
		return
	}
	sig := snapshot.Sign(a.state.Key, body)
	z, err := snapshot.Compress(body)
	if err != nil {
		a.failLocked("compress", err)
		return
	}
	next.Previous = sig.SHA256
	// saving the chain before buffering, so a failed save never sends two snapshots with one sequence number
	if err := a.Store.Save(ctx, &next); err != nil {
		a.failLocked("save state", err)
		return
	}
	a.state = &next
	if err := a.Buffer.Add(Entry{ID: s.GetId(), Sequence: next.Sequence, CapturedAt: now, Signature: sig, Body: z}, now); err != nil {
		a.failLocked("buffer", err)
		return
	}
	a.pending = append(a.pending, pendingSnapshot{id: s.GetId(), content: content, trigger: trigger})
	a.lastSnapshot = now
	a.Log.Info("snapshot", "id", s.GetId(), a.sequenceKey(), next.Sequence, "objects", len(s.GetResources()), "bytes", len(z), "trigger", trigger)
	// naming each type the capture couldnt read, like a CRD added after the chart's RBAC was rendered, which a helm upgrade fixes
	for _, f := range s.GetFindings() {
		if f.GetCode() == "LIST_FAILED" || f.GetCode() == collect.ListDenied || f.GetCode() == snapshot.UnreadGroups || f.GetCode() == snapshot.RBACPolicyMissing || f.GetCode() == snapshot.RBACSyncFailed || f.GetCode() == snapshot.AccessPolicyMissing {
			// invoking shown on the detail, a type's name comes from the cluster and could hold a credential, its defined below
			a.Log.Warn("not read", "code", f.GetCode(), "detail", shown(f.GetMessage()))
		}
		if f.GetCode() == snapshot.UnreadAggregatedResource || f.GetCode() == snapshot.UnreadCRDNeedsOptIn {
			a.Log.Info("not read, opt-in", "code", f.GetCode(), "resource", shownAll(f.GetNames()), "detail", shown(f.GetMessage()))
		}
	}
}

// latestContentLocked gives back the user hash of the newest snapshot still buffered, or the last one handed over, for a caller holding the lock
// a watch snapshot the same as one waiting in the buffer would only add a copy behind it
func (a *Agent) latestContentLocked() string {
	// going through the pending snapshots newest first for one still in the buffer, the buffer may have dropped some as too old or too big
	for i := len(a.pending) - 1; i >= 0; i-- {
		if a.Buffer.Has(a.pending[i].id) {
			return a.pending[i].content
		}
	}
	return a.lastContent
}

// handedOverLocked takes a snapshot the destination took and when it was captured, and moves lastContent to its user hash, for a caller holding the lock
// pending snapshots older than it are gone from the buffer, so theyre forgotten too
func (a *Agent) handedOverLocked(id string, capturedAt time.Time) {
	// going through the pending snapshots for this one
	for i, p := range a.pending {
		if p.id != id {
			continue
		}
		a.lastContent = p.content
		// checking if it was a watch or start snapshot, if so a timer snapshot right after it is skipped
		if p.trigger == triggerWatch || p.trigger == triggerStart {
			a.lastCloseCall = capturedAt
		}
		a.pending = a.pending[i+1:]
		return
	}
}

// droppedLocked takes a snapshot the destination refused for good and moves lastContent to its user hash, as a hand-over would, for a caller holding the lock
// sending the same content again would be refused again, so only a change to the user's objects, a timer or a request tries again
func (a *Agent) droppedLocked(id string) {
	// going through the pending snapshots for this one
	for i, p := range a.pending {
		if p.id == id {
			a.lastContent = p.content
			a.pending = slices.Delete(a.pending, i, i+1)
			return
		}
	}
}

// forgetLocked takes a snapshot that left the buffer without being taken, and stops tracking it, lastContent stays as it was, for a caller holding the lock
func (a *Agent) forgetLocked(id string) {
	a.pending = slices.DeleteFunc(a.pending, func(p pendingSnapshot) bool { return p.id == id })
}

// sequenceKey is the log key for a snapshot's sequence, collector_sequence for a collector, whose sequence isn't the one ingest sees
func (a *Agent) sequenceKey() string {
	if a.Collector {
		return "collector_sequence"
	}
	return "sequence"
}

// Drain sends the buffered snapshots oldest first, stopping at the first one the destination cant take now
func (a *Agent) Drain(ctx context.Context) {
	a.mu.Lock()
	wait := a.Now().Before(a.nextTry)
	a.mu.Unlock()
	if wait {
		return
	}
	a.Buffer.Trim(a.Now())
	for ctx.Err() == nil {
		e, ok, err := a.Buffer.Oldest()
		if err != nil {
			a.fail("buffer", err)
			// an unreadable entry would block every later one, so its set aside, counted and logged, and the next one is tried
			if ok {
				a.Buffer.SetAside(e.ID, err)
				a.mu.Lock()
				a.forgetLocked(e.ID)
				a.mu.Unlock()
				continue
			}
			return
		}
		if !ok {
			return
		}
		// giving each send a deadline, so a destination that never answers cant hold up captures, which share this loop, the gatekeeper's is longer as it checks before it answers
		timeout := SendTimeout
		if _, ok := a.Dest.(*Gate); ok {
			timeout = gateSendTimeout
		}
		sctx, cancel := context.WithTimeout(ctx, timeout)
		outcome, err := a.Dest.Send(sctx, e)
		cancel()
		a.mu.Lock()
		switch outcome {
		case Delivered:
			a.Buffer.Done(e.ID)
			// handing the snapshot over is what moves lastContent, handedOverLocked is defined above
			a.handedOverLocked(e.ID, e.CapturedAt)
			a.lastSend = a.Now().UTC()
			a.backoff = 0
			a.nextTry = time.Time{}
			if err != nil {
				// delivered with a note, like quarantined for review
				a.Log.Warn("sent", "id", e.ID, a.sequenceKey(), e.Sequence, "note", errorText(err))
			} else {
				a.Log.Info("sent", "id", e.ID, a.sequenceKey(), e.Sequence, "to", a.Dest.Name())
			}
			a.mu.Unlock()
		case Drop:
			a.Buffer.Done(e.ID)
			// invoking droppedLocked so the refused content is the baseline and platform churn doesnt send it again, its defined above
			a.droppedLocked(e.ID)
			a.rejected++
			a.failLocked("send", err)
			a.Log.Error("dropped", "id", e.ID, a.sequenceKey(), e.Sequence, "reason", "the destination refused it for good")
			a.mu.Unlock()
		default:
			a.backoff = min(max(a.backoff*2, minBackoff), maxBackoff)
			// waiting at least as long as the destination asked, when it said
			a.nextTry = a.Now().Add(uplink.Wait(err, a.backoff))
			a.failLocked("send", err)
			a.mu.Unlock()
			return
		}
	}
}

// Health gives back the agent's health now
func (a *Agent) Health() Health {
	n, bytes, dropped := a.Buffer.Stats()
	a.mu.Lock()
	defer a.mu.Unlock()
	// a collector's health stays in the cluster, the gatekeeper reports its own to ingest
	topology := agentprotocol.TopologySingle
	if _, ok := a.Dest.(*Gate); ok {
		topology = agentprotocol.TopologySplit
	}
	return Health{AgentVersion: a.Version, BufferBytes: bytes, BufferSnapshots: n, LastSnapshotAt: stamp(a.lastSnapshot),
		LastSendAt: stamp(a.lastSend), LastError: a.lastErr, DroppedSnapshots: dropped + a.rejected, Permissions: a.permissions, Topology: topology,
		SnapshotOnRequest: true}
}

// reportHealth sends the health to a destination that takes it, and tells if its answer asked for a snapshot
func (a *Agent) reportHealth(ctx context.Context) bool {
	r, ok := a.Dest.(HealthReporter)
	if !ok {
		return false
	}
	reply, err := r.ReportHealth(ctx, a.Health())
	if err != nil {
		a.Log.Warn("health report failed", "error", errorText(err))
		return false
	}
	return reply.SnapshotNow
}

// fail records and logs an error, the agent carries on
func (a *Agent) fail(what string, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.failLocked(what, err)
}

// failLocked is fail for a caller holding the lock
func (a *Agent) failLocked(what string, err error) {
	if err == nil {
		err = errors.New("failed")
	}
	text := errorText(err)
	a.lastErr = what + ": " + text
	a.Log.Error(what, "error", text)
}

// errorText gives an error's text for a log line or health
// the text can come from outside, like a destination's answer or a header line it sent, so what a server sent is cut out first, then one that holds a credential shape is never kept, sent or logged
func errorText(err error) string {
	// invoking redact.Scrub first, so an API server's, a webhook's or the network's error is its class and structure alone, its defined in pkg/redact/errtext.go
	text := uplink.CutQuoted(redact.Scrub(err))
	if redact.HasCredential(text) {
		return "(an error that looked like it held a credential, left out)"
	}
	return text
}

// shownAll is shown for each of names
func shownAll(names []string) []string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = shown(n)
	}
	return out
}

// shown gives back a value read from the cluster for a log line, redact.Placeholder when it holds a credential
// names and field managers are anything a client chose, and nothing redacts them before theyre logged
func shown(s string) string {
	if redact.HasCredential(s) {
		return redact.Placeholder
	}
	return s
}

// userHash takes a snapshot and gives back a hash of the manifests export writes from it, the objects it keeps as it writes them, in sorted order
// the files export works out from the snapshot's inventory, like the restore steps' reference copies under restore/, arent in it, the next timer snapshot records a change to them
// the platform's own objects, finished Jobs and objects being deleted are left out, and Helm release records never reach the snapshot's objects
// a finished one-off Job counts by its name and uid alone, see oneOffJobs
// the manifests are normalized already, so resourceVersion, managedFields and status dont change it
func userHash(s *snapshotv1alpha1.Snapshot) string {
	h := sha256.New()
	// invoking FluxReleases and Manifest so each object is hashed as export writes it, theyre defined in pkg/emit/exportset/exportset.go
	flux := exportset.FluxReleases(s.GetResources())
	// going over each object export keeps, invoking Kept for them sorted, its defined in pkg/emit/exportset/exportset.go
	for _, r := range exportset.Kept(s) {
		m, err := exportset.Manifest(r, flux)
		// checking if the manifest couldnt be rewritten, if so its stored form stands in, export would fail on it anyway
		if err != nil {
			m = []byte(r.GetManifestJson())
		}
		_, _ = h.Write([]byte(r.GetApiVersion() + "\x00" + r.GetKind() + "\x00" + r.GetNamespace() + "\x00" + r.GetName() + "\x00"))
		_, _ = h.Write(m)
		_, _ = h.Write([]byte{0})
	}
	// invoking oneOffJobs so a Job that finished before the capture still counts, export leaves it out but its a change the user made, its defined below
	for _, id := range oneOffJobs(s) {
		_, _ = h.Write([]byte("job\x00" + id + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// cronJobScheduled is the annotation the CronJob controller puts on each Job it makes, from Kubernetes 1.28
const cronJobScheduled = "batch.kubernetes.io/cronjob-scheduled-timestamp"

// oneOffJobs takes a snapshot and gives back "<namespace>/<name>/<uid>" of each finished Job export leaves out as ran once, sorted
// a one-off Job, like a migration, often finishes inside the settle time, so by the capture its only a record, and without this its run would wait for the timer
// the uid tells a Job run again under the same name from the last one, the platform's Jobs and a CronJob's Jobs, which come and go on its schedule, are left out
func oneOffJobs(s *snapshotv1alpha1.Snapshot) []string {
	var out []string
	// going through the objects for finished Jobs
	for _, r := range s.GetResources() {
		// invoking RanOnce and Platform, theyre defined in pkg/emit/exportset/exportset.go, and cronJobRun, its defined below
		if r.GetApiVersion() != "batch/v1" || r.GetKind() != "Job" || !exportset.RanOnce(r) || exportset.Platform(r) || cronJobRun(r) {
			continue
		}
		out = append(out, r.GetNamespace()+"/"+r.GetName()+"/"+r.GetSourceUid())
	}
	slices.Sort(out)
	return out
}

// cronJobRun tells if a CronJob made the Job r, by the annotation the CronJob controller sets, or the owner the capture names when the CronJob wasnt collected
// a Job whose CronJob was collected never reaches the snapshot, its the CronJob's child
func cronJobRun(r *snapshotv1alpha1.Resource) bool {
	// checking if the capture kept it with a CronJob owner it didnt collect, the snapshot has no owner references
	if slices.ContainsFunc(r.GetFindings(), func(f *snapshotv1alpha1.Finding) bool {
		return f.GetCode() == "OWNER_NOT_EXPORTED" && strings.HasPrefix(f.GetMessage(), "controller owner CronJob ")
	}) {
		return true
	}
	var m struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	// checking if the manifest reads, if not its taken as a one-off Job
	if json.Unmarshal([]byte(r.GetManifestJson()), &m) != nil {
		return false
	}
	_, ok := m.Metadata.Annotations[cronJobScheduled]
	return ok
}

// stamp formats a time for health, empty for never
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
