package localroom

import (
	"context"
	"slices"
	"time"

	"github.com/4piu/agent-teamup/internal/connectorprotocol"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
)

type LimitObservation struct {
	Subject  string
	Source   string
	At       time.Time
	ResetsAt *time.Time
	// ResetOnly amends an open hold with post-refusal runtime evidence.
	RefusalAt time.Time
	// RecoveryOnly applies evidence from a startup scan to a hold already saved.
	RecoveryOnly  bool
	ResetOnly     bool
	Succeeded     bool
	PersonStarted bool
	// Taken names native intake items known to have run in the completed turn.
	// A nil list means the app didn't provide that evidence.
	Taken   []string
	Waiting []string
}

// ObserveLimitDelivery enqueues native evidence for this room's owner-run
// delivery actor. The subject is from the observation, never from the room.
func (room *Room) ObserveLimitDelivery(ctx context.Context, observed LimitObservation) {
	if observed.Subject == "" || observed.At.IsZero() || room.options.ManagedContext != nil {
		return
	}
	actor, err := room.ensureDeliveryActor()
	if err == nil {
		_ = actor.post(ctx, deliveryEvent{kind: "limit-observation", observed: observed, generation: room.SessionGeneration()})
	}
}

func (a *deliveryActor) observeLimit(ctx context.Context, e deliveryEvent) {
	o := e.observed
	if e.generation != a.room.SessionGeneration() || o.Subject != a.room.Attachment().NativeSubject {
		return
	}
	if !a.loaded && !a.load(ctx) {
		a.limitObservation = &e
		return
	}
	r := a.workingRecord()
	if r.LimitSubject != "" && r.LimitSubject != o.Subject {
		r.LimitObservedAt = nil
		r.LimitAccepted = nil
		clearDeliveryHold(&r)
	}
	if o.RecoveryOnly && (r.LimitHold == nil || !o.At.After(r.LimitHold.Since)) {
		return
	}
	if r.LimitObservedAt != nil {
		last := *r.LimitObservedAt
		if o.At.Before(last) || o.At.Equal(last) && !o.ResetOnly && !o.PersonStarted {
			return
		}
	}
	if o.Succeeded || o.PersonStarted {
		if r.LimitHold != nil {
			accountForNativeWaiting(&r)
		}
		settled := false
		if o.Succeeded {
			settled = a.settleLimitBatch(&r, o.Taken)
		}
		if r.LimitHold != nil || settled {
			at := o.At.UTC()
			r.LimitSubject = o.Subject
			r.LimitObservedAt = &at
			clearDeliveryHold(&r)
			a.save(ctx, r, a.afterSave)
			a.dirty = true
		}
		return
	}
	if o.Source == "" || o.ResetOnly && r.LimitHold == nil {
		return
	}
	h := r.LimitHold
	afterSave := ""
	if h == nil {
		r.LimitSubject = o.Subject
		h = &connectorchat.DeliveryLimitHold{Since: o.At.UTC(), Source: o.Source}
		r.LimitHold = h
		var refused []string
		r.LimitAccepted = slices.DeleteFunc(r.LimitAccepted, func(batch connectorchat.AcceptedLimitBatch) bool {
			if batch.NativeID != "" && slices.Contains(o.Waiting, batch.NativeID) {
				return false
			}
			if h.Refused == nil {
				h.Refused = &connectorchat.LandingBatch{ID: batch.ID, Attempt: 1, Through: batch.Through, Shown: batch.Shown}
			}
			refused = append(refused, batch.Shown...)
			return true
		})
		addLimitReplay(&r, refused)
		if a.confirmWaitingAdmission(&r, o.Waiting) {
			afterSave = "seen"
		}
	}
	if o.At.Before(h.Since) || o.ResetOnly && o.Source != h.Source {
		return
	}
	observedAt := o.At.UTC()
	r.LimitObservedAt = &observedAt
	retryBase := observedAt
	if o.ResetOnly {
		retryBase = o.RefusalAt.UTC()
		if retryBase.Before(h.Since) || retryBase.After(observedAt) {
			return
		}
	}
	h.ResetsAt = nil
	interval := a.room.deliverySettings().LimitRetryIntervalMS
	h.RetryAt = retryBase.Add(time.Duration(interval) * time.Millisecond)
	if o.ResetsAt != nil {
		reset := o.ResetsAt.UTC()
		h.ResetsAt = &reset
		if reset.After(retryBase) && reset.Before(h.RetryAt) {
			h.RetryAt = reset
		}
	}
	a.save(ctx, r, afterSave)
}

// A positively identified inbox item proves admission even if the submit
// response is still in flight. Save it with the hold and leave its cursor
// frozen until the hold ends.
func (a *deliveryActor) confirmWaitingAdmission(r *connectorchat.DeliveryRecord, waiting []string) bool {
	port, ok := a.port.(interface{ NativeIntakeID(batchID string) string })
	if !ok || r.Batch == nil || len(waiting) == 0 {
		return false
	}
	nativeID := port.NativeIntakeID(r.Batch.ID)
	if nativeID == "" || !slices.Contains(waiting, nativeID) {
		return false
	}
	r.LimitAccepted = append(r.LimitAccepted, acceptedLimitBatch(r.Batch, nativeID))
	r.LimitReplay = slices.DeleteFunc(r.LimitReplay, func(id string) bool {
		return slices.Contains(r.Batch.Shown, id)
	})
	if a.nativeCancel != nil {
		a.nativeCancel()
	}
	a.nativeActive = false
	a.completedAdmission = ""
	a.completedNativeIDs = nil
	a.finishAccepted(r)
	return true
}

func acceptedLimitBatch(batch *connectorchat.LandingBatch, nativeID string) connectorchat.AcceptedLimitBatch {
	return connectorchat.AcceptedLimitBatch{ID: batch.ID, Through: batch.Through, Shown: batch.Shown, NativeID: nativeID}
}

func (a *deliveryActor) settleLimitBatch(r *connectorchat.DeliveryRecord, taken []string) bool {
	if taken != nil {
		remaining := slices.DeleteFunc(r.LimitAccepted, func(batch connectorchat.AcceptedLimitBatch) bool {
			return batch.NativeID != "" && slices.Contains(taken, batch.NativeID)
		})
		settled := len(remaining) != len(r.LimitAccepted)
		r.LimitAccepted = remaining
		if a.nativeActive && r.Batch != nil {
			// The matching receipt can still be waiting in the actor mailbox.
			a.completedNativeIDs = append(a.completedNativeIDs, taken...)
		}
		return settled || len(taken) > 0
	}
	if len(r.LimitAccepted) > 0 {
		r.LimitAccepted = r.LimitAccepted[1:]
		return true
	}
	if a.nativeActive && r.Batch != nil {
		a.completedAdmission = r.Batch.ID
		return true
	}
	return false
}

func clearDeliveryHold(r *connectorchat.DeliveryRecord) {
	r.LimitHold = nil
	r.LimitTryNow = false
	if len(r.LimitAccepted) == 0 && r.LimitObservedAt == nil {
		r.LimitSubject = ""
	}
}

func addLimitReplay(r *connectorchat.DeliveryRecord, ids []string) {
	known := make(map[string]bool, len(r.LimitReplay)+len(ids))
	for _, id := range r.LimitReplay {
		known[id] = true
	}
	for _, id := range ids {
		if !known[id] {
			r.LimitReplay = append(r.LimitReplay, id)
			known[id] = true
		}
	}
}

func (a *deliveryActor) requestLimitRetry(ctx context.Context, generation uint64) {
	if !a.loaded || generation != a.generation || !a.room.IsCurrentSession(generation) {
		return
	}
	r := a.workingRecord()
	if r.LimitHold != nil && !r.LimitTryNow {
		r.LimitTryNow = true
		a.save(ctx, r, "")
	}
}

func (a *deliveryActor) syncLimitStatus(ctx context.Context, hold *connectorchat.DeliveryLimitHold) {
	a.room.mu.Lock()
	next := hold.Status()
	if a.room.limitHold.Equal(next) {
		a.room.mu.Unlock()
		return
	}
	a.room.limitHold = next
	a.room.limitApp = a.room.options.Profile.DisplayPrefix
	if a.port != nil {
		a.room.limitApp = a.port.Name()
	}
	a.room.mu.Unlock()
	if err := a.room.putStatus(connectorchat.Passive(ctx)); err != nil {
		a.fail(err)
	}
}

func (a *deliveryActor) limitDeliveryGate(ctx context.Context, now time.Time, paused bool) bool {
	h := a.record.LimitHold
	if h == nil {
		return false
	}
	a.hold("app reached its usage limit")
	policy := a.room.deliverySettings().LimitResume
	manual := a.record.LimitTryNow
	if !manual && policy == "never" || paused || a.nativeActive {
		return true
	}
	if !manual && now.Before(h.RetryAt) {
		a.nextDue = h.RetryAt
		return true
	}
	record, summary, ok := a.limitResumeWindow(ctx)
	if !ok {
		return true
	}
	if !manual && policy == "mail" &&
		h.Refused == nil && len(record.LimitReplay) == 0 && record.Batch == nil &&
		a.clearLimitWithoutMail(ctx, record, summary) {
		return true
	}
	if a.port == nil || a.resumeBusy() {
		return true
	}
	a.planLimitLanding(ctx, record, summary, true)
	return true
}

// A receipt processed during a hold could not advance the cursor. Once the
// hold ends, count any explicitly still-queued native batches as delivered.
func accountForNativeWaiting(r *connectorchat.DeliveryRecord) {
	for _, batch := range r.LimitAccepted {
		r.DeliveredThrough = max(r.DeliveredThrough, batch.Through)
	}
	r.ReadAhead = slices.DeleteFunc(r.ReadAhead, func(item connectorchat.ReadAheadItem) bool {
		return item.Sequence <= r.DeliveredThrough
	})
}

func (a *deliveryActor) limitResumeWindow(ctx context.Context) (connectorchat.DeliveryRecord, connectorchat.LandingSummary, bool) {
	record, summary := a.record.Clone(), a.summary
	accountForNativeWaiting(&record)
	if record.DeliveredThrough == a.record.DeliveredThrough {
		return record, summary, true
	}
	summary, generation, err := a.room.deliverySummary(ctx, record.DeliveredThrough, record.InstructionsThrough)
	if err != nil {
		a.failHold(err)
		return record, summary, false
	}
	return record, summary, generation == a.generation && a.room.IsCurrentSession(generation)
}

// clearLimitWithoutMail checks the same fixed window as ordinary delivery.
// Read-ahead IDs must match the window before the cursor can advance.
func (a *deliveryActor) clearLimitWithoutMail(ctx context.Context, r connectorchat.DeliveryRecord, summary connectorchat.LandingSummary) bool {
	if summary.Count > 0 {
		maxMessages := a.settings().MessageCount
		if summary.Count > int64(len(r.ReadAhead)) || summary.Count > int64(maxMessages) {
			return false
		}
		window, generation, err := a.room.newestDeliveryMessages(ctx, r.DeliveredThrough, summary.ThroughSequence, maxMessages)
		if err != nil {
			a.failHold(err)
			return true
		}
		if generation != a.generation || !a.room.IsCurrentSession(generation) {
			return true
		}
		if !allDeliveryRead(window, summary.Count, r.ReadAhead) {
			return false
		}
		r.DeliveredThrough = summary.ThroughSequence
		r.ReadAhead = []connectorchat.ReadAheadItem{}
	}
	clearDeliveryHold(&r)
	a.dirty = true
	a.save(ctx, r, "")
	return true
}

func (a *deliveryActor) resumeBusy() bool {
	if port, ok := a.port.(interface{ ResumeBusy() bool }); ok {
		return port.ResumeBusy()
	}
	return a.port.State().Busy
}

func (a *deliveryActor) planLimitLanding(ctx context.Context, r connectorchat.DeliveryRecord, summary connectorchat.LandingSummary, resume bool) bool {
	if a.port == nil {
		return false
	}
	cfg := a.settings()
	id, err := identity.Generate("bat")
	if err != nil {
		a.failHold(err)
		return true
	}
	cfg.BatchID, cfg.Attempt = id, 1
	owed, err := a.batchMessages(ctx, connectorchat.LandingBatch{Shown: r.LimitReplay})
	if err != nil {
		a.failHold(err)
		return true
	}
	// A limit can arrive before the app confirms admission. Those IDs are
	// owed, but their sequences are still above the frozen delivery cursor.
	// Keep them out of the waiting window while they are accounted for by replay.
	window := r.Clone()
	for _, message := range owed {
		if message.AcceptedSequence > window.DeliveredThrough {
			window.ReadAhead = append(window.ReadAhead, connectorchat.ReadAheadItem{
				ID: message.ID, Sequence: message.AcceptedSequence, Urgent: message.Priority == "urgent",
			})
		}
	}
	var newest []connectorchat.Message
	if summary.Count > 0 && cfg.MessageCount > 0 {
		var generation uint64
		newest, generation, err = a.room.newestDeliveryMessages(ctx, r.DeliveredThrough, summary.ThroughSequence, cfg.MessageCount)
		if err != nil {
			a.failHold(err)
			return true
		}
		if generation != a.generation || !a.room.IsCurrentSession(generation) {
			return true
		}
	}
	plan := connectorchat.PlanLimitLanding(summary, newest, owed, window, cfg, resume, a.port.EncodedSize)
	if plan.Err != nil {
		a.failHold(plan.Err)
		return true
	}
	if plan.Batch == nil {
		return false
	}
	// Persist the sequences selected from an unfinished window with the
	// batch. They become read-ahead only when the app accepts the batch.
	r.LimitPartialReads = nil
	for _, message := range append(owed, newest...) {
		if message.AcceptedSequence > plan.Batch.Through &&
			slices.Contains(plan.Batch.Shown, message.ID) &&
			!slices.ContainsFunc(r.LimitPartialReads, func(item connectorchat.ReadAheadItem) bool { return item.ID == message.ID }) {
			r.LimitPartialReads = append(r.LimitPartialReads, connectorchat.ReadAheadItem{
				ID: message.ID, Sequence: message.AcceptedSequence, Urgent: message.Priority == "urgent",
			})
		}
	}
	clearDeliveryHold(&r)
	r.Batch = plan.Batch
	a.prompt = plan.Prompt
	a.promptUrgent = resume || summary.Urgent.Count > 0
	a.dirty = a.dirty || r.DeliveredThrough != a.record.DeliveredThrough
	a.save(ctx, r, "submit")
	return true
}

func (room *Room) observeLimitRetry(ctx context.Context, generation uint64, event connectorprotocol.LimitRetryEvent) error {
	if event.MemberID != room.Attachment().MemberID {
		return nil
	}
	room.mu.RLock()
	actor := room.delivery
	room.mu.RUnlock()
	if actor == nil {
		return nil
	}
	return actor.post(ctx, deliveryEvent{kind: "limit-retry", generation: generation})
}
