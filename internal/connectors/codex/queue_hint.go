package codex

import (
	"context"
	"errors"
	"sync"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

// queuedHint is the one waiting Teamup follow-up a BYOC session may hold in
// the native queue. It lives in memory for one attached session: a restart
// adopts nothing, and an item the user queued is never in it.
//
// Decision: edit the one tracked item instead of adding another. Serves: one
// waiting follow-up that carries the current mailbox line. Evidence: the
// native queue lists, edits and deletes items through a helper app-server on
// the same Codex home, and an edited item runs once with the edited text.
// Alternative: refuse to add while an item is believed queued; that strands
// mail when the item ran unnoticed. Cost: reliance on an experimental API,
// with plain adding as the fallback.
//
// An uncertain add leaves no ID, so the next wake adds again; an uncertain
// edit keeps the ID, and the next wake lists before touching it. An extra
// follow-up is accepted over a lost one.
type queuedHint struct {
	mu          sync.Mutex
	generation  uint64
	id          string
	unsupported bool
}

// bind drops everything learned for a previous attached session.
func (hint *queuedHint) bind(generation uint64) {
	if hint.generation != generation {
		hint.generation, hint.id, hint.unsupported = generation, "", false
	}
}

// queueHint submits the mailbox line for this wake: it edits the tracked
// item when it is still queued, and adds otherwise.
func (room *localRoom) queueHint(ctx context.Context, text string) nativeQueueOutcome {
	hint := &room.hint
	hint.mu.Lock()
	defer hint.mu.Unlock()
	hint.bind(room.SessionGeneration())
	if hint.id != "" && !hint.unsupported {
		if outcome, spent := room.editTrackedHint(ctx, text); spent {
			return outcome
		}
	}
	outcome := runNativeQueue(ctx, room.codexBinary, room.subject, text)
	hint.id = ""
	if outcome.state == "succeeded" && !hint.unsupported {
		hint.id = outcome.submissionID
	}
	return outcome
}

// editTrackedHint reports spent when the wake was handled by an edit, or
// refused in a way that must not be repeated; otherwise the caller adds.
func (room *localRoom) editTrackedHint(ctx context.Context, text string) (nativeQueueOutcome, bool) {
	hint := &room.hint
	ctx, cancel := context.WithTimeout(ctx, queueCommandTimeout)
	defer cancel()
	session, err := openQueueSession(ctx, room.codexBinary)
	if err != nil {
		return nativeQueueOutcome{}, false
	}
	defer session.close()
	items, err := session.list(room.subject)
	if err != nil {
		return room.hintSyncFailed(err)
	}
	queued := false
	for _, item := range items {
		queued = queued || item.ID == hint.id
	}
	if !queued {
		hint.id = ""
		return nativeQueueOutcome{}, false
	}
	err = session.update(room.subject, hint.id, text)
	if err == nil {
		return nativeQueueOutcome{state: "succeeded", code: "native_queue_updated",
			summary: "Codex updated the queued wake-up for the bound thread; reading is not implied.", submissionID: hint.id}, true
	}
	var refusal *queueRPCError
	switch {
	case errors.As(err, &refusal) && refusal.unsupported():
		hint.unsupported, hint.id = true, ""
		return nativeQueueOutcome{}, false
	case errors.As(err, &refusal) && refusal.notFound():
		hint.id = ""
		return nativeQueueOutcome{}, false
	case errors.As(err, &refusal):
		return nativeQueueOutcome{state: "failed", code: "native_queue_update_refused",
			summary: "Codex refused to update the queued wake-up; the earlier item is still queued."}, true
	}
	return nativeQueueOutcome{state: "outcome_unknown", code: "native_result_unknown",
		summary: "The Codex queue update did not return a result; it may have been applied and is not repeated."}, true
}

// hintSyncFailed handles a failed list, which changes nothing: add one new item.
func (room *localRoom) hintSyncFailed(err error) (nativeQueueOutcome, bool) {
	var refusal *queueRPCError
	if errors.As(err, &refusal) && refusal.unsupported() {
		room.hint.unsupported = true
	}
	room.hint.id = ""
	return nativeQueueOutcome{}, false
}

// settleQueuedHint deletes the tracked item once nothing is unread. A failed
// summary read, a nonzero count, or a failed or uncertain delete keeps it.
func (room *localRoom) settleQueuedHint(ctx context.Context) {
	hint := &room.hint
	hint.mu.Lock()
	defer hint.mu.Unlock()
	hint.bind(room.SessionGeneration())
	if hint.id == "" || hint.unsupported {
		return
	}
	summary, err := room.MailboxSummary(connectorchat.Passive(ctx))
	if err != nil || summary.UnreadTotal != 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, queueCommandTimeout)
	defer cancel()
	session, err := openQueueSession(ctx, room.codexBinary)
	if err != nil {
		return
	}
	defer session.close()
	// A removed item and an already-gone item both leave nothing to track.
	if _, err := session.delete(room.subject, hint.id); err == nil {
		hint.id = ""
	}
}

// queuedHintSettler is implemented by the BYOC room that tracks a hint.
type queuedHintSettler interface {
	settleQueuedHint(ctx context.Context)
}

func settleQueuedHint(ctx context.Context, room any) {
	if settler, ok := room.(queuedHintSettler); ok {
		settler.settleQueuedHint(ctx)
	}
}
