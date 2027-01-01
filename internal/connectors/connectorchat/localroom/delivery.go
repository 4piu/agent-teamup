package localroom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/logrotate"
	"github.com/4piu/agent-teamup/internal/settings"
)

var routeCounter atomic.Uint64

// NewRouteID returns a route identity no other call in this process returned.
func NewRouteID(prefix string) string {
	return fmt.Sprintf("%s-%d", prefix, routeCounter.Add(1))
}

type DeliveryOutcome string

const (
	DeliveryAccepted  DeliveryOutcome = "accepted"
	DeliveryRefused   DeliveryOutcome = "refused"
	DeliveryUncertain DeliveryOutcome = "uncertain"
	// DeliveryNotTaken is a definite "the app did not take the prompt" (a managed
	// app that dropped it before take-in). Unlike an uncertain outcome it cannot
	// have reached the conversation, so it doesn't count toward the hand-over
	// bound and shows no diagnostic.
	DeliveryNotTaken DeliveryOutcome = "not_taken"
)

type DeliveryResult struct {
	Outcome  DeliveryOutcome
	Err      error
	NativeID string
}
type DeliveryAppState struct{ Busy, CanSteer bool }

type ReplayMode int

const (
	ReplayNewID ReplayMode = iota
	ReplaySameID
)

// DeliveryPort is the native boundary. Implementations report the actual
// encoder and accepting/restart signals; calls must return on cancellation.
// State and encoding are observations, not another delivery policy owner.
type DeliveryPort interface {
	Name() string
	// RouteID names the native route the next Submit would use. It changes when
	// that route is re-established and is the same for every call on one route.
	RouteID() string
	ReplayMode() ReplayMode
	Capacity() int64
	// EncodedSize includes the complete native envelope and batch identity.
	EncodedSize(connectorchat.Prompt) int
	State() DeliveryAppState
	// Submit receives one saved batch; bool means urgent. An invocation is
	// an attempt. Accepted means the app actually admitted the prompt to its
	// queue/intake, not merely that a socket write succeeded. A model-free
	// stand-in observes its own intake and returns this same accepting signal.
	Submit(context.Context, connectorchat.Prompt, bool) DeliveryResult
	// Lookup checks the saved batch after uncertainty/restart. Only Accepted
	// proves the app has it; the actor owns any decision to re-render/re-land.
	Lookup(context.Context, connectorchat.LandingBatch) DeliveryResult
}

// Withdrawer is an optional delivery port ability.
type Withdrawer interface {
	// Withdraw ends the in-flight submission of batchID if the app hasn't
	// taken it. A true result makes Submit return DeliveryRefused with
	// ErrWithdrawn. A false result changes nothing.
	Withdraw(batchID string) bool
}

var ErrWithdrawn = errors.New("withdrawn: its messages were read first")

// offerSubmission carries read-ahead to a port that registers the offer
// inside Submit, where the actor cannot yet withdraw it.
type offerSubmission struct {
	context.Context
	read atomic.Bool
}

func (s *offerSubmission) ReadBeforeOffer() bool { return s.read.Load() }

type deliveryEvent struct {
	kind       string
	port       DeliveryPort
	items      []connectorchat.ReadAheadItem
	result     DeliveryResult
	id         string
	generation uint64
	diagnostic string
	done       chan struct{}
	observed   LimitObservation
}

// Only this goroutine owns or writes the record. Native helpers return
// immutable results through events and never touch this state.
type deliveryActor struct {
	room                        *Room
	events                      chan deliveryEvent
	port                        DeliveryPort
	record                      connectorchat.DeliveryRecord
	revision                    int64
	generation                  uint64
	loaded                      bool
	unloadedReads               bool
	summary                     connectorchat.LandingSummary
	dirty                       bool
	summaryRequested            atomic.Bool
	nextCheck, nextDue, retryAt time.Time
	pending                     *connectorchat.DeliveryRecord
	prompt                      connectorchat.Prompt
	promptUrgent                bool
	needsSubmission             bool
	skipPlan                    bool
	afterSave                   string
	nativeActive                bool
	offerSubmission             *offerSubmission
	submitStartedAt             time.Time
	nativeCancel                context.CancelFunc
	workers                     sync.WaitGroup
	now                         func() time.Time
	log, trace                  func(string)
	heldKey                     string
	pauseNamed                  bool // the current pause has been written to the trace
	heldAt                      time.Time
	saveLine, problemLine       string
	lastInterval                int64
	managedMailReported         bool
	limitObservation            *deliveryEvent
	completedAdmission          string
	completedNativeIDs          []string
	// Hand-over state of the batch in flight, in memory only.
	handed     int
	batchRoute string
	waiting    bool
	waitUntil  time.Time
	waitLine   string
}

func (room *Room) ensureDeliveryActor() (*deliveryActor, error) {
	room.mu.Lock()
	if room.closed {
		room.mu.Unlock()
		return nil, room.closedErr()
	}
	if room.delivery != nil {
		a := room.delivery
		room.mu.Unlock()
		return a, nil
	}
	a := &deliveryActor{room: room, events: make(chan deliveryEvent, 1), record: connectorchat.EmptyDeliveryRecord(), now: time.Now,
		log: room.logDiagnostic, trace: room.Trace}
	room.delivery = a
	room.mu.Unlock()
	if err := room.StartWorker(a.runDelivery); err != nil {
		return nil, err
	}
	return a, nil
}

// StartDelivery installs the connector's one native port after attachment.
// Whole-tool reads can start the same actor before a native port is enabled.
func (room *Room) StartDelivery(port DeliveryPort) error {
	if port == nil {
		return errors.New("delivery port is required")
	}
	a, err := room.ensureDeliveryActor()
	if err != nil {
		return err
	}
	return a.post(room.ctx, deliveryEvent{kind: "port", port: port})
}
func (room *Room) DeliveryChanged() { room.notifyDelivery("state") }
func (room *Room) notifyDelivery(kind string) {
	room.mu.RLock()
	a := room.delivery
	room.mu.RUnlock()
	if a != nil {
		if kind == "hint" || kind == "reset" {
			// Preserve summary invalidation even when a state wake already
			// occupies the one-slot channel, including during an HTTP call.
			a.summaryRequested.Store(true)
		}
		// These are coalescible wake hints. Never wait here: reattachment or
		// status publication may be completing the actor's own HTTP request.
		// Session identity and current state are re-read at every evaluation.
		select {
		case a.events <- deliveryEvent{kind: kind}:
		default:
		}
	}
}
func (a *deliveryActor) post(ctx context.Context, event deliveryEvent) error {
	select {
	case a.events <- event:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-a.room.ctx.Done():
		return a.room.ctx.Err()
	case <-a.room.fenced:
		return a.room.closedErr()
	}
}

func (room *Room) noteDeliverySchemaViolation(line string) {
	room.mu.Lock()
	a := room.delivery
	if a == nil {
		room.deliveryDiagnostics = []string{line}
	}
	room.mu.Unlock()
	if a != nil {
		_ = a.post(room.ctx, deliveryEvent{kind: "schema", diagnostic: line})
	} else {
		room.logDiagnostic(line)
	}
}

func (room *Room) ReportWholeMessages(ctx context.Context, items []connectorchat.ReadAheadItem) error {
	if len(items) == 0 {
		return nil
	}
	a, err := room.ensureDeliveryActor()
	if err != nil {
		return err
	}
	done := make(chan struct{})
	if err := a.post(ctx, deliveryEvent{kind: "read", items: append([]connectorchat.ReadAheadItem(nil), items...), done: done}); err != nil {
		return err
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-room.fenced:
		return room.closedErr()
	}

}
func (room *Room) DeliveryDiagnostics() []string {
	room.mu.RLock()
	defer room.mu.RUnlock()
	return append([]string(nil), room.deliveryDiagnostics...)
}
func (a *deliveryActor) publishDeliveryDiagnostics() {
	lines := []string{}
	if a.saveLine != "" {
		lines = append(lines, a.saveLine)
	}
	if a.problemLine != "" {
		lines = append(lines, a.problemLine)
	}
	if a.waitLine != "" {
		lines = append(lines, a.waitLine)
	}
	if a.record.SeenDropped > 0 {
		lines = append(lines, fmt.Sprintf("Seen could not be recorded for %d messages: the room did not accept Seen reports.", a.record.SeenDropped))
	}
	a.room.mu.Lock()
	a.room.deliveryDiagnostics = lines
	a.room.mu.Unlock()
}

func (a *deliveryActor) runDelivery(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		if a.nativeCancel != nil {
			a.nativeCancel()
		}
		a.workers.Wait()
	}()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-a.room.fenced:
			return
		case event := <-a.events:
			a.handle(ctx, event)
		case <-timer.C:
		}
		if ctx.Err() != nil {
			return
		}
		now := a.now()
		a.step(ctx, now)
		next := a.nextCheck
		if next.IsZero() || !next.After(now) {
			next = now.Add(time.Duration(a.interval()) * time.Millisecond)
		}
		for _, candidate := range []time.Time{a.nextDue, a.retryAt} {
			if candidate.After(now) && candidate.Before(next) {
				next = candidate
			}
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(next.Sub(now))
	}
}
func (a *deliveryActor) interval() int64 {
	v := a.room.deliverySettings().FetchIntervalMS
	if v == 0 {
		return settings.Defaults().FetchIntervalMS
	}
	return v
}
func (a *deliveryActor) settings() connectorchat.LandingSettings {
	s := a.room.deliverySettings()
	a.room.mu.RLock()
	cfg := connectorchat.LandingSettings{MessageCount: int(s.LandMessageCount),
		SelfMemberID: a.room.attachment.MemberID, Members: append([]connectorchat.Member(nil), a.room.contextSnapshot.Members...), ChannelNames: map[string]string{}, PrivateMailChannels: map[string]bool{}}
	for _, c := range a.room.contextSnapshot.Channels {
		cfg.ChannelNames[c.ID] = c.Name
		if c.Kind == "private_mail" {
			cfg.PrivateMailChannels[c.ID] = true
		}
	}
	a.room.mu.RUnlock()
	if a.port != nil {
		cfg.App = a.port.Name()
		cfg.RouteCapacity = a.port.Capacity()
	}
	return cfg
}
func (a *deliveryActor) fail(err error) {
	if a.problemLine != err.Error() {
		a.log(err.Error())
	}
	a.problemLine = err.Error()
	a.publishDeliveryDiagnostics()
	if APIErrorCode(err) == "replaced" || APIErrorCode(err) == "not_a_member" || APIErrorCode(err) == "member_dismissed" {
		a.room.markFenced(err)
	}
}

func (a *deliveryActor) handle(ctx context.Context, e deliveryEvent) {
	if e.done != nil {
		defer close(e.done)
	}
	switch e.kind {
	case "port":
		if a.port != nil {
			a.fail(errors.New("delivery port already installed"))
			return
		}
		a.port = e.port
		a.dirty = true
	case "limit-observation":
		a.observeLimit(ctx, e)
	case "limit-retry":
		a.requestLimitRetry(ctx, e.generation)
	case "connect":
		a.resetSession()
	case "hint", "reset":
		a.dirty = true
	case "state":
		// State changes re-evaluate the current summary without fetching it.
	case "schema":
		a.problemLine = e.diagnostic
		a.log(e.diagnostic)
		a.publishDeliveryDiagnostics()
	case "read":
		if !a.loaded {
			if !a.load(ctx) {
				a.unloadedReads = true
			}
		}
		// Reads admitted while a record save is pending must not be lost.
		// The actor serializes them into that same candidate rather than a queue.
		r := a.record.Clone()
		after := "seen"
		if a.pending != nil {
			r = a.pending.Clone()
			after = a.afterSave
		}
		ids := []string{}
		for _, item := range e.items {
			if identity.Validate(item.ID, "msg") != nil || item.Sequence < 1 {
				continue
			}
			ids = append(ids, item.ID)
			if item.Sequence <= r.DeliveredThrough {
				continue
			}
			found := false
			for _, v := range r.ReadAhead {
				found = found || v.ID == item.ID
			}
			if !found {
				r.ReadAhead = append(r.ReadAhead, item)
			}
		}
		mergePendingSeen(&r, ids)
		limit := a.settings().MessageCount
		sort.SliceStable(r.ReadAhead, func(i, j int) bool { return r.ReadAhead[i].Sequence > r.ReadAhead[j].Sequence })
		if len(r.ReadAhead) > limit {
			r.ReadAhead = r.ReadAhead[:limit]
		}
		if a.loaded {
			a.save(ctx, r, after)
		} else {
			a.pending = &r
			a.afterSave = "seen"
		}
		a.dirty = true
	case "native", "lookup":
		batch := a.record.Batch
		if a.pending != nil {
			batch = a.pending.Batch
		}
		if e.generation != a.generation || batch == nil || e.id != batch.ID {
			return
		}
		a.nativeActive = false
		a.offerSubmission = nil
		if e.result.Outcome == DeliveryAccepted {
			a.accept(ctx, e.result.NativeID)
			return
		}
		if e.kind == "lookup" {
			if a.waiting && a.now().Before(a.waitUntil) {
				next := a.now().Add(time.Duration(a.interval()) * time.Millisecond)
				if next.After(a.waitUntil) {
					next = a.waitUntil
				}
				a.retryAt = next
				return
			}
			a.replay(ctx)
			return
		}
		if e.result.Outcome == DeliveryRefused {
			a.refuse(ctx, e.result.Err)
			return
		}
		if e.result.Outcome == DeliveryNotTaken {
			// Definite: forget this hand-over and offer the batch again at the
			// normal spacing, when the app is next idle.
			if a.handed > 0 {
				a.handed--
			}
			// The reason is shown once per drop; the "hasn't
			// confirmed" wait text is not, because nothing is being waited on.
			if e.result.Err != nil {
				a.log(e.result.Err.Error())
				a.problemLine = e.result.Err.Error()
				a.publishDeliveryDiagnostics()
			}
			a.retryAt = a.submitStartedAt.Add(time.Duration(a.interval()) * time.Millisecond)
			if a.record.Batch.Resume {
				a.needsSubmission = true
			}
			return
		}
		// Space repeated handovers from their start. A native timeout has
		// already consumed the interval; an immediate error must still wait.
		if e.result.Err != nil {
			a.log(e.result.Err.Error())
			a.problemLine = e.result.Err.Error()
			a.publishDeliveryDiagnostics()
		}
		a.retryAt = a.submitStartedAt.Add(time.Duration(a.interval()) * time.Millisecond)
		if a.handed >= 2 {
			// After the second uncertain hand-over on a route the batch waits and
			// is offered again at most once per low_delay_ms.
			spacing := a.holdSpacing()
			if !a.waiting {
				a.waiting = true
				a.waitLine = fmt.Sprintf("%s hasn't confirmed the last mail. Teamup offers it again every %d minutes until %s takes it.",
					a.port.Name(), max(int64(1), int64(spacing/time.Minute)), a.port.Name())
				a.log(a.waitLine)
				a.publishDeliveryDiagnostics()
			}
			a.waitUntil = a.submitStartedAt.Add(spacing)
			a.retryAt = a.now().Add(time.Duration(a.interval()) * time.Millisecond)
			if a.retryAt.After(a.waitUntil) {
				a.retryAt = a.waitUntil
			}
		}
	}
}

// holdSpacing is the member's low_delay_ms, never shorter than the fetch
// interval; a low delay of -1 (low mail never lands) uses the default.
func (a *deliveryActor) holdSpacing() time.Duration {
	low := a.room.deliverySettings().LowDelayMS
	if low < 0 {
		low = settings.Defaults().LowDelayMS
	}
	if i := a.interval(); low < i {
		low = i
	}
	return time.Duration(low) * time.Millisecond
}

// clearHandover forgets the hand-over state of a batch that ended or whose
// route changed.
func (a *deliveryActor) clearHandover() {
	a.handed = 0
	a.waiting = false
	a.waitUntil = time.Time{}
	if a.waitLine != "" {
		a.waitLine = ""
		a.publishDeliveryDiagnostics()
	}
}

// A new session adopts durable authority. Carry only unconfirmed whole-read
// metadata into that adoption; never carry an old session's proposed landing.
func (a *deliveryActor) resetSession() {
	if a.nativeCancel != nil {
		a.nativeCancel()
	}
	a.nativeActive = false
	a.offerSubmission = nil
	a.completedAdmission = ""
	a.completedNativeIDs = nil
	a.submitStartedAt = time.Time{}
	a.batchRoute = ""
	a.clearHandover()
	if a.pending != nil {
		reads := connectorchat.EmptyDeliveryRecord()
		known := map[string]bool{}
		for _, id := range a.record.SeenPending {
			known[id] = true
		}
		for _, id := range a.pending.SeenPending {
			if !known[id] {
				reads.SeenPending = append(reads.SeenPending, id)
			}
		}
		known = map[string]bool{}
		for _, v := range a.record.ReadAhead {
			known[v.ID] = true
		}
		for _, v := range a.pending.ReadAhead {
			if !known[v.ID] {
				reads.ReadAhead = append(reads.ReadAhead, v)
			}
		}
		reads.SeenDropped = a.pending.SeenDropped - a.record.SeenDropped
		if reads.SeenDropped < 0 {
			reads.SeenDropped = 0
		}
		a.pending = &reads
		a.unloadedReads = true
	}
	a.loaded = false
	a.dirty = true
	a.needsSubmission = false
	a.prompt = connectorchat.Prompt{}
	a.nextCheck = time.Time{}
	a.retryAt = time.Time{}
}

func (a *deliveryActor) load(ctx context.Context) bool {
	raw, generation, err := a.room.getClientRecord(ctx)
	if err != nil {
		a.fail(err)
		return false
	}
	if !a.room.IsCurrentSession(generation) {
		return false
	}
	r := connectorchat.EmptyDeliveryRecord()
	if raw.Revision != 0 {
		r, err = connectorchat.DecodeDeliveryRecord(raw.Body)
		if err != nil {
			a.fail(err)
			return false
		}
	}
	a.record = r
	a.revision = raw.Revision
	a.traceLine(fmt.Sprintf("record loaded rev %d: delivered through %d, instructions through %d", a.revision, r.DeliveredThrough, r.InstructionsThrough))
	a.generation = generation
	a.loaded = true
	if a.unloadedReads && a.pending != nil {
		local := a.pending
		merged := r.Clone()
		mergePendingSeen(&merged, local.SeenPending)
		merged.SeenDropped += local.SeenDropped
		known := map[string]bool{}
		for _, v := range merged.ReadAhead {
			known[v.ID] = true
		}
		for _, v := range local.ReadAhead {
			if !known[v.ID] && v.Sequence > merged.DeliveredThrough {
				merged.ReadAhead = append(merged.ReadAhead, v)
				known[v.ID] = true
			}
		}
		sort.SliceStable(merged.ReadAhead, func(i, j int) bool { return merged.ReadAhead[i].Sequence > merged.ReadAhead[j].Sequence })
		if l := a.settings().MessageCount; len(merged.ReadAhead) > l {
			merged.ReadAhead = merged.ReadAhead[:l]
		}
		a.pending = &merged
		a.afterSave = "seen"
		a.unloadedReads = false
	}
	a.dirty = true
	subject := a.room.Attachment().NativeSubject
	if r.LimitSubject != "" && r.LimitSubject != subject {
		candidate := a.workingRecord()
		candidate.LimitAccepted = nil
		candidate.LimitObservedAt = nil
		if candidate.Batch != nil && candidate.Batch.Resume {
			candidate.Batch = nil
			candidate.LimitPartialReads = nil
		}
		clearDeliveryHold(&candidate)
		a.save(ctx, candidate, "seen")
	} else {
		a.syncLimitStatus(ctx, r.LimitHold)
	}
	a.problemLine = ""
	a.publishDeliveryDiagnostics()
	return true
}

func (a *deliveryActor) step(ctx context.Context, now time.Time) {
	if a.summaryRequested.Swap(false) {
		a.dirty = true
	}
	if a.skipPlan {
		a.skipPlan = false
		a.hold("not the current session")
		return
	}
	if a.room.closedErr() != nil {
		a.hold("room closed")
		return
	}
	if a.loaded && !a.room.IsCurrentSession(a.generation) {
		a.resetSession()
	}
	a.nextDue = time.Time{}
	interval := a.interval()
	if interval != a.lastInterval {
		a.lastInterval = interval
		a.nextCheck = now.Add(time.Duration(interval) * time.Millisecond)
	}
	if !a.loaded {
		if !a.load(ctx) {
			a.nextCheck = now.Add(time.Duration(interval) * time.Millisecond)
			a.hold("room not loaded")
			return
		}
		a.nextCheck = now.Add(time.Duration(interval) * time.Millisecond)
	}
	if e := a.limitObservation; e != nil {
		a.limitObservation = nil
		a.observeLimit(ctx, *e)
	}
	check := !now.Before(a.nextCheck)
	if check {
		a.nextCheck = now.Add(time.Duration(interval) * time.Millisecond)
		a.dirty = true
	}
	if a.pending != nil {
		if check || !a.retryAt.After(now) {
			a.flushSave(ctx)
		}
		if a.pending != nil {
			a.holdSaving(now)
			return
		}
	}
	if check {
		a.reportSeen(ctx)
		if a.pending != nil {
			a.holdSaving(now)
			return
		}
	}
	// Paused mail reads nothing: the actor only keeps the
	// "waiting to be checked" mark, and the one read happens on resume.
	paused := connectorchat.MailPaused(a.room)
	if paused {
		a.dirty = true
	} else {
		a.pauseNamed = false
	}
	if a.dirty && !paused {
		summary, generation, err := a.room.deliverySummary(ctx, a.record.DeliveredThrough, a.record.InstructionsThrough)
		if err != nil {
			a.failHold(err)
			return
		}
		if generation != a.generation || !a.room.IsCurrentSession(generation) {
			a.hold("not the current session")
			return
		}
		a.summary = summary
		a.dirty = false
	}
	if a.managedLimitGate(ctx, now, paused) || a.limitDeliveryGate(ctx, now, paused) {
		return
	}
	if a.record.Batch != nil {
		if a.port != nil && !a.nativeActive && a.pending == nil && a.batchRoute != "" && a.port.RouteID() != a.batchRoute {
			// A new route: the batch goes to Lookup first, then may be handed over
			// twice at the normal spacing on it.
			a.batchRoute = ""
			a.clearHandover()
			a.needsSubmission = false
			a.prompt = connectorchat.Prompt{}
			a.retryAt = time.Time{}
		}
		a.holdBatch(ctx, now)
		return
	}
	if paused {
		// Paused mail reads nothing, so whether mail waits is unknown: the
		// hold is named without that check.
		a.holdNamed("mail paused")
		return
	}
	if len(a.record.LimitReplay) > 0 && a.planLimitLanding(ctx, a.record.Clone(), a.summary, false) {
		return
	}
	if a.summary.Count == 0 {
		a.clearHold()
		return
	}
	cfg := a.settings()
	// An all-read advance is independent of a native route and of the due
	// window. Verify it against the exact window before advancing.
	var newest []connectorchat.Message
	if a.summary.Count <= int64(len(a.record.ReadAhead)) && a.summary.Count <= int64(cfg.MessageCount) {
		var err error
		newest, _, err = a.room.newestDeliveryMessages(ctx, a.record.DeliveredThrough, a.summary.ThroughSequence, cfg.MessageCount)
		if err != nil {
			a.failHold(err)
			return
		}
		if allDeliveryRead(newest, a.summary.Count, a.record.ReadAhead) {
			r := a.record.Clone()
			r.DeliveredThrough = a.summary.ThroughSequence
			r.ReadAhead = []connectorchat.ReadAheadItem{}
			a.save(ctx, r, "")
			a.dirty = true
			return
		}
	}
	if reason := a.landingBlock(); reason != "" {
		a.hold(reason)
		return
	}
	state := a.port.State()
	urgent := a.summary.Urgent.Count > 0
	if state.Busy && (!urgent || !state.CanSteer) {
		a.hold("app busy")
		return
	}
	dueSettings := a.room.deliverySettings()
	due, dueKind, err := deliveryDueKind(a.summary, dueSettings, now)
	if err != nil {
		a.failHold(err)
		return
	}
	if due.IsZero() {
		a.hold("nothing due: " + mailOff(a.summary, dueSettings))
		return
	}
	if now.Before(due) {
		a.nextDue = due
		a.hold("waiting for the "+dueKind+" delay until", " "+due.UTC().Format(traceTime))
		return
	}
	if cfg.MessageCount > 0 && newest == nil {
		var err error
		var generation uint64
		newest, generation, err = a.room.newestDeliveryMessages(ctx, a.record.DeliveredThrough, a.summary.ThroughSequence, cfg.MessageCount)
		if err != nil {
			a.failHold(err)
			return
		}
		if generation != a.generation || !a.room.IsCurrentSession(generation) {
			a.hold("not the current session")
			return
		}
	}
	id, err := identity.Generate("bat")
	if err != nil {
		a.failHold(err)
		return
	}
	cfg.BatchID = id
	cfg.Attempt = 1
	plan := connectorchat.PlanLanding(a.summary, newest, a.record, cfg, a.port.EncodedSize)
	a.publishDeliveryDiagnostics()
	if plan.Err != nil {
		a.failHold(plan.Err)
		return
	}
	if plan.AdvanceOnly {
		r := a.record.Clone()
		r.DeliveredThrough = a.summary.ThroughSequence
		r.ReadAhead = []connectorchat.ReadAheadItem{}
		a.save(ctx, r, "")
		a.dirty = true
		return
	}
	if plan.Batch == nil {
		return
	}
	a.clearHold()
	a.traceLine(fmt.Sprintf("read %d messages through %d, batch %s", len(plan.Batch.Shown), plan.Batch.Through, plan.Batch.ID))
	r := a.record.Clone()
	r.Batch = plan.Batch
	a.prompt = plan.Prompt
	a.promptUrgent = a.summary.Urgent.Count > 0
	a.save(ctx, r, "submit")
	if a.pending != nil {
		a.holdSaving(now)
	}
}

func deliveryDue(s connectorchat.LandingSummary, cfg settings.Settings, now time.Time) (time.Time, error) {
	due, _, err := deliveryDueKind(s, cfg, now)
	return due, err
}

// deliveryDueKind is deliveryDue and the priority whose delay sets the time.
func deliveryDueKind(s connectorchat.LandingSummary, cfg settings.Settings, now time.Time) (time.Time, string, error) {
	if s.Urgent.Count > 0 {
		return now, "urgent", nil
	}
	var due time.Time
	kind := ""
	for _, v := range []struct {
		name  string
		p     connectorchat.PrioritySummary
		delay int64
	}{{"normal", s.Normal, cfg.NormalDelayMS}, {"low", s.Low, cfg.LowDelayMS}} {
		if v.p.Count == 0 || v.delay < 0 {
			continue
		}
		if v.p.OldestSentAt == nil {
			return due, kind, errors.New("delivery summary omitted oldest_sent_at")
		}
		at, err := time.Parse(time.RFC3339Nano, *v.p.OldestSentAt)
		if err != nil {
			return due, kind, err
		}
		at = at.Add(time.Duration(v.delay) * time.Millisecond)
		if due.IsZero() || at.Before(due) {
			due, kind = at, v.name
		}
	}
	return due, kind, nil
}

// mailOff names the waiting mail whose priority is switched off.
func mailOff(s connectorchat.LandingSummary, cfg settings.Settings) string {
	var off []string
	if s.Normal.Count > 0 && cfg.NormalDelayMS < 0 {
		off = append(off, "normal mail off")
	}
	if s.Low.Count > 0 && cfg.LowDelayMS < 0 {
		off = append(off, "low mail off")
	}
	return strings.Join(off, ", ")
}

// holdSaving names a record save that is waiting to retry.
func (a *deliveryActor) holdSaving(now time.Time) {
	at := a.retryAt
	if at.IsZero() {
		at = now
	}
	a.hold("saving the delivery record, retry at", " "+at.UTC().Format(traceTime))
}

// failHold records a failed read as a problem and names it as the hold.
func (a *deliveryActor) failHold(err error) {
	a.fail(err)
	a.hold("couldn't read waiting mail", ": "+logrotate.TraceText(err.Error()))
}

func (a *deliveryActor) save(ctx context.Context, r connectorchat.DeliveryRecord, after string) {
	deferred := a.pending != nil && a.retryAt.After(a.now())
	a.pending = &r
	a.afterSave = after
	if !deferred {
		a.flushSave(ctx)
	}
}
func (a *deliveryActor) workingRecord() connectorchat.DeliveryRecord {
	if a.pending != nil {
		return a.pending.Clone()
	}
	return a.record.Clone()
}
func (a *deliveryActor) flushSave(ctx context.Context) {
	if a.pending == nil {
		return
	}
	body, err := connectorchat.EncodeDeliveryRecord(*a.pending)
	if err != nil {
		a.fail(err)
		a.retryAt = a.now().Add(time.Duration(a.interval()) * time.Millisecond)
		return
	}
	revision, generation, err := a.room.putClientRecord(ctx, a.revision, body, a.generation)
	if err != nil {
		if errors.Is(err, errDeliveryGenerationChanged) {
			a.resetSession()
			return
		}
		if APIErrorCode(err) == "revision_conflict" {
			a.pending = nil
			a.afterSave = ""
			a.loaded = false
			a.load(ctx)
			return
		}
		if APIErrorCode(err) == "record_too_large" {
			line := fmt.Sprintf("Delivery record could not be saved: %d bytes is over the room's 65536-byte limit.", len(body))
			if a.saveLine == "" {
				a.log(line)
			}
			a.saveLine = line
			a.publishDeliveryDiagnostics()
		} else {
			a.fail(err)
		}
		a.retryAt = a.now().Add(time.Duration(a.interval()) * time.Millisecond)
		return
	}
	if generation != a.generation || !a.room.IsCurrentSession(generation) {
		a.resetSession()
		return
	}
	oldDropped := a.record.SeenDropped
	previousReads := a.record.ReadAhead
	a.record = a.pending.Clone()
	a.revision = revision
	a.withdrawReadOffer(previousReads)
	a.traceLine(fmt.Sprintf("record saved rev %d: delivered through %d, instructions through %d", a.revision, a.record.DeliveredThrough, a.record.InstructionsThrough))
	a.pending = nil
	action := a.afterSave
	a.afterSave = ""
	a.retryAt = time.Time{}
	a.saveLine = ""
	a.problemLine = ""
	if oldDropped == 0 && a.record.SeenDropped > 0 {
		a.log(fmt.Sprintf("Seen could not be recorded for %d messages: the room did not accept Seen reports.", a.record.SeenDropped))
	}
	a.publishDeliveryDiagnostics()
	a.syncLimitStatus(ctx, a.record.LimitHold)
	if action == "submit" {
		a.needsSubmission = true
		if reason := a.native(ctx, false, a.prompt); reason != "" {
			a.hold(reason)
		}
	}
	if action == "seen" {
		a.reportSeen(ctx)
	}
}

// Check committed reads, including reads that were saved on a later retry.
func (a *deliveryActor) withdrawReadOffer(previous []connectorchat.ReadAheadItem) {
	port, ok := a.port.(Withdrawer)
	batch := a.record.Batch
	if !ok || !a.nativeActive || batch == nil {
		return
	}
	for _, item := range a.record.ReadAhead {
		if item.Sequence <= a.record.DeliveredThrough || item.Sequence > batch.Through {
			continue
		}
		if !slices.ContainsFunc(previous, func(old connectorchat.ReadAheadItem) bool { return old.ID == item.ID }) {
			// Publish the read before asking the port to withdraw. The
			// port may still be entering Submit on the native goroutine.
			if a.offerSubmission != nil {
				a.offerSubmission.read.Store(true)
			}
			port.Withdraw(batch.ID)
			return
		}
	}
}

func (a *deliveryActor) native(ctx context.Context, lookup bool, prompt connectorchat.Prompt) (held string) {
	if a.port == nil || a.record.Batch == nil || a.nativeActive || a.record.LimitHold != nil {
		return ""
	}
	b := *a.record.Batch
	urgent := a.promptUrgent
	if !lookup {
		if reason := a.landingBlock(); reason != "" {
			return reason
		}
		if !a.room.IsCurrentSession(a.generation) {
			return "not the current session"
		}
		if prompt.Text == "" {
			messages, err := a.batchMessages(ctx, b)
			if err != nil {
				a.fail(err)
				return "room not loaded"
			}
			urgent = b.Resume || b.V > 0
			for _, m := range messages {
				urgent = urgent || m.Priority == "urgent"
			}
			for _, v := range a.record.ReadAhead {
				urgent = urgent || (v.Sequence <= b.Through && v.Urgent)
			}
			prompt, err = connectorchat.RebuildLandingAttempt(b, messages, a.settings(), a.port.EncodedSize)
			if err != nil {
				if errors.Is(err, connectorchat.ErrLandingRouteCapacity) {
					a.refuse(ctx, err)
				} else {
					a.fail(err)
				}
				return ""
			}
		} else {
			// Fresh plans already fit their stored budget. Only re-rendered names
			// receive the ruled exception after the Seen fallback above.
			budget := a.port.Capacity()
			if n := a.port.EncodedSize(prompt); n < 0 || int64(n) > budget {
				a.refuse(ctx, connectorchat.ErrLandingRouteCapacity)
				return ""
			}
		}
		state := a.port.State()
		if b.Resume && a.resumeBusy() || state.Busy && (!urgent || !state.CanSteer) {
			return "app busy"
		}
		a.needsSubmission = false
	}
	a.prompt = connectorchat.Prompt{}
	port := a.port
	generation := a.generation
	ctx, cancel := context.WithCancel(ctx)
	a.nativeCancel = cancel
	a.nativeActive = true
	if !lookup {
		if _, ok := port.(Withdrawer); ok {
			a.offerSubmission = &offerSubmission{Context: ctx}
			ctx = a.offerSubmission
		}
		a.submitStartedAt = a.now()
		a.batchRoute = a.port.RouteID()
		a.handed++
	}
	a.workers.Add(1)
	go func() {
		defer a.workers.Done()
		defer cancel()
		kind := "native"
		var result DeliveryResult
		if lookup {
			kind = "lookup"
			result = port.Lookup(ctx, b)
		} else {
			if !a.room.IsCurrentSession(generation) {
				result = DeliveryResult{Outcome: DeliveryUncertain, Err: errDeliveryGenerationChanged}
			} else if b.Resume && connectorchat.MailPaused(a.room) {
				result = DeliveryResult{Outcome: DeliveryNotTaken}
			} else if connectorchat.MailPaused(a.room) {
				result = DeliveryResult{Outcome: DeliveryRefused, Err: errors.New("mail is paused")}
			} else {
				result = port.Submit(ctx, prompt, urgent)
			}
		}
		_ = a.post(ctx, deliveryEvent{kind: kind, id: b.ID, generation: generation, result: result})
	}()
	return ""
}
func (a *deliveryActor) batchMessages(ctx context.Context, b connectorchat.LandingBatch) ([]connectorchat.Message, error) {
	messages := make([]connectorchat.Message, 0, len(b.Shown))
	for _, shown := range b.Shown {
		document, err := a.room.Message(connectorchat.Passive(ctx), shown)
		if err != nil {
			return nil, err
		}
		body, err := json.Marshal(document)
		if err != nil {
			return nil, err
		}
		var m connectorchat.Message
		if err = json.Unmarshal(body, &m); err != nil {
			return nil, err
		}
		messages = append(messages, m)
	}
	return messages, nil
}

// An over-capacity replay and a native refusal share the same transition.
func (a *deliveryActor) refuse(ctx context.Context, err error) {
	r := a.workingRecord()
	batchID := r.Batch.ID
	r.Batch = nil
	r.LimitPartialReads = nil
	a.needsSubmission = false
	a.prompt = connectorchat.Prompt{}
	a.batchRoute = ""
	a.clearHandover()
	a.save(ctx, r, "")
	a.skipPlan = true
	if errors.Is(err, ErrWithdrawn) {
		a.traceLine(fmt.Sprintf("Withdrew the waiting delivery %s: the agent read its messages first.", batchID))
	} else if err != nil {
		a.log(err.Error())
		a.problemLine = err.Error()
		a.publishDeliveryDiagnostics()
	}
}

func (a *deliveryActor) replay(ctx context.Context) {
	if a.record.Batch == nil {
		return
	}
	r := a.workingRecord()
	switch a.port.ReplayMode() {
	case ReplaySameID:
		// The native inbox makes a repeated batch ID idempotent.
	case ReplayNewID:
		id, err := identity.Generate("bat")
		if err != nil {
			a.fail(err)
			return
		}
		r.Batch.ID = id
	default:
		a.fail(errors.New("unsupported native replay mode"))
		return
	}
	r.Batch.Attempt++
	a.save(ctx, r, "submit")
}
func (a *deliveryActor) accept(ctx context.Context, nativeID string) {
	r := a.workingRecord()
	b := r.Batch
	if b == nil {
		return
	}
	a.traceLine(fmt.Sprintf("land_started %s, delivered through %d", b.ID, b.Through))
	subject := a.room.Attachment().NativeSubject
	completed := a.completedAdmission == b.ID || nativeID != "" && slices.Contains(a.completedNativeIDs, nativeID)
	a.completedAdmission = ""
	a.completedNativeIDs = nil
	if h := r.LimitHold; h != nil {
		if !completed {
			if h.Refused == nil {
				h.Refused = b
			}
			addLimitReplay(&r, b.Shown)
		}
	} else {
		if !b.Resume && b.Through == r.DeliveredThrough && len(b.Shown) == 0 && b.K > 0 {
			r.LimitReplay = nil
		}
		r.DeliveredThrough = b.Through
		r.InstructionsThrough = b.InstructionsThrough
		r.LimitReplay = slices.DeleteFunc(r.LimitReplay, func(id string) bool { return slices.Contains(b.Shown, id) })
		if _, supportsLimit := a.port.(interface{ ResumeBusy() bool }); supportsLimit && subject != "" && !completed {
			r.LimitSubject = subject
			r.LimitAccepted = append(r.LimitAccepted, acceptedLimitBatch(b, nativeID))
		}
	}
	a.finishAccepted(&r)
	a.save(ctx, r, "seen")
}

func (a *deliveryActor) finishAccepted(r *connectorchat.DeliveryRecord) {
	mergePendingSeen(r, r.Batch.Shown)
	r.Batch = nil
	a.batchRoute = ""
	a.clearHandover()
	read := []connectorchat.ReadAheadItem{}
	for _, item := range r.LimitPartialReads {
		if !slices.ContainsFunc(r.ReadAhead, func(existing connectorchat.ReadAheadItem) bool { return item.ID == existing.ID }) {
			r.ReadAhead = append(r.ReadAhead, item)
		}
	}
	sort.SliceStable(r.ReadAhead, func(i, j int) bool { return r.ReadAhead[i].Sequence > r.ReadAhead[j].Sequence })
	for _, v := range r.ReadAhead {
		if v.Sequence > r.DeliveredThrough {
			read = append(read, v)
		}
	}
	r.ReadAhead = read[:min(100, len(read))]
	r.LimitPartialReads = nil
	a.dirty = true
}

func mergePendingSeen(r *connectorchat.DeliveryRecord, ids []string) {
	known := map[string]bool{}
	for _, id := range r.SeenPending {
		known[id] = true
	}
	for _, id := range ids {
		if !known[id] {
			r.SeenPending = append(r.SeenPending, id)
			known[id] = true
		}
	}
	if n := len(r.SeenPending) - connectorchat.MaxPendingSeen; n > 0 {
		r.SeenPending = append([]string{}, r.SeenPending[n:]...)
		r.SeenDropped += int64(n)
	}
}
func (a *deliveryActor) reportSeen(ctx context.Context) {
	if a.pending != nil || len(a.record.SeenPending) == 0 {
		return
	}
	ids := append([]string(nil), a.record.SeenPending...)
	_, err := a.room.MarkSeen(connectorchat.Passive(ctx), ids)
	if err != nil {
		var refusal interface{ APIErrorStatus() int }
		if !errors.As(err, &refusal) || refusal.APIErrorStatus() < 400 || refusal.APIErrorStatus() >= 500 {
			return
		}
		if APIErrorCode(err) == "replaced" || APIErrorCode(err) == "not_a_member" {
			a.fail(err)
			return
		}
		// Definitive per-ID failures must not discard unrelated IDs.
		r := a.record.Clone()
		retained := []string{}
		changed := false
		for _, id := range ids {
			_, e := a.room.MarkSeen(connectorchat.Passive(ctx), []string{id})
			var definite interface{ APIErrorStatus() int }
			if e == nil {
				changed = true
				r.SeenDropped = 0
				continue
			}
			if APIErrorCode(e) == "replaced" || APIErrorCode(e) == "not_a_member" || APIErrorCode(e) == "member_dismissed" {
				a.fail(e)
				return
			}
			if errors.As(e, &definite) && definite.APIErrorStatus() >= 400 && definite.APIErrorStatus() < 500 {
				a.log(fmt.Sprintf("Seen not recorded for %s: %s.", id, e.Error()))
				changed = true
			} else {
				retained = append(retained, id)
			}
		}
		if changed {
			r.SeenPending = retained
			a.save(ctx, r, "")
		}
		return
	}
	r := a.record.Clone()
	r.SeenPending = []string{}
	r.SeenDropped = 0
	a.save(ctx, r, "")
}

// allDeliveryRead checks the fixed window without settling it. A limit
// gate can use the same check while the cursor is frozen.
func allDeliveryRead(window []connectorchat.Message, count int64, readAhead []connectorchat.ReadAheadItem) bool {
	if int64(len(window)) != count {
		return false
	}
	for _, message := range window {
		if !slices.ContainsFunc(readAhead, func(item connectorchat.ReadAheadItem) bool {
			return item.ID == message.ID
		}) {
			return false
		}
	}
	return true
}

// landingBlock names the first gate that stops a landing: no link, no session,
// membership or paused mail. Empty means none.
func (a *deliveryActor) landingBlock() string {
	switch {
	case a.port == nil:
		return "no link"
	case !a.room.sessionConnected():
		return "no session"
	case a.room.OwnMember().Membership != "active":
		return "membership not active"
	case connectorchat.MailPaused(a.room):
		return "mail paused"
	}
	return ""
}

// holdBatch advances a batch in flight and names why it did not move.
func (a *deliveryActor) holdBatch(ctx context.Context, now time.Time) {
	b := a.record.Batch
	switch {
	case a.port == nil:
		a.hold("no link")
	case a.nativeActive && a.batchRoute != "" && a.port.RouteID() != a.batchRoute:
		a.hold("batch for another route " + a.batchRoute)
	case a.nativeActive:
		a.hold("batch in flight "+b.ID, " since "+a.submitStartedAt.UTC().Format(traceTime))
	case a.retryAt.After(now):
		a.hold("waiting to retry "+b.ID, " at "+a.retryAt.UTC().Format(traceTime))
	default:
		var reason string
		if a.needsSubmission {
			reason = a.native(ctx, false, a.prompt)
		} else {
			reason = a.native(ctx, true, connectorchat.Prompt{})
		}
		if reason != "" {
			a.hold(reason)
		} else {
			a.clearHold()
		}
	}
}

const traceTime = "2006-01-02T15:04:05.000Z"

// holdRepeat is how often an unchanged hold is written again, so a reader of
// the trace sees it is still current.
const holdRepeat = 10 * time.Minute

// hold writes `held: <reason>[detail]` once, again when the reason (the key,
// without its detail) changes, and every holdRepeat while unchanged. Only a
// member with unseen mail is held.
func (a *deliveryActor) hold(key string, detail ...string) {
	if a.record.Batch == nil && a.summary.Count == 0 {
		a.clearHold()
		return
	}
	a.holdNamed(key, detail...)
}

// holdNamed writes the hold without asking whether mail is known to wait.
func (a *deliveryActor) holdNamed(key string, detail ...string) {
	now := a.now()
	// A pause is named once until it clears, whatever other holds come between. Other holds repeat.
	if key == "mail paused" {
		if a.pauseNamed {
			return
		}
		a.pauseNamed = true
	} else if key == a.heldKey && now.Sub(a.heldAt) < holdRepeat {
		return
	}
	a.heldKey, a.heldAt = key, now
	a.traceLine("held: " + key + strings.Join(detail, ""))
}

func (a *deliveryActor) clearHold() { a.heldKey = "" }

func (a *deliveryActor) traceLine(text string) {
	if a.trace != nil {
		a.trace(text)
	}
}
