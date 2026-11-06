package worker

import (
	"context"
	"fmt"
)

// Room command IDs use cmd_. A local dismissal has no command or result, but
// uses the same durable keep-removal steps and reconnect retry as a command.
func dismissalID(member string) string { return "member_removed:" + member }

func (a *Actor) dismissalPending() bool {
	return a.operation != nil && a.operation.Kind == "remove" && a.operation.CommandID == dismissalID(a.worker.MemberID)
}

func (a *Actor) beginDismissal(ctx context.Context) error {
	w := cloneWorker(a.worker)
	w.State, w.RunSwitch = "removed", "stopped"
	w.SubState, w.Reason, w.RecoveringSinceUS, w.ResumesAtUS = nil, nil, nil, nil
	w.UpdatedAtUS = a.options.Now().UTC().UnixMicro()
	op := operationRecord{MemberID: w.MemberID, CommandID: dismissalID(w.MemberID), Kind: "remove", Args: []byte(`{"conversation":"keep"}`), Snapshot: []byte(`{"conversation":"keep"}`), Phase: "forward", Commit: roomCommit{State: "committed"}, Steps: []journalStep{{Step: "stop_app", Status: "pending"}}, StartedAtUS: w.UpdatedAtUS}
	// Dismissal supersedes any unfinished work. Replace its journal atomically
	// with the terminal state, so a restart cannot resume the old operation.
	tx, err := a.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `DELETE FROM operation WHERE member_id=?`, w.MemberID); err != nil {
		return err
	}
	if err = putWorker(ctx, tx, w); err != nil {
		return err
	}
	if err = putOperation(ctx, tx, op); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	a.worker, a.operation = w, &op
	a.resuming, a.resumeAfterJoin = false, false
	a.queue, a.waitingModel, a.applyingModel = nil, nil, nil
	a.dropQueued(a.leftRunningReason(w.State))
	a.cancelTimers()
	if a.options.Log != nil {
		a.options.Log(fmt.Sprintf("Worker %s removed: the room no longer has this member.", w.MemberID))
	}
	return nil
}

func (a *Actor) advanceDismissal(ctx context.Context) error {
	a.waitingConnect = false
	for a.dismissalPending() {
		wait, err := a.advance(ctx)
		if err != nil || wait {
			return err
		}
	}
	return nil
}

// Include commands fetched by the host before it dispatches them, as well as
// commands already waiting in this actor. Their requested option owns cleanup.
func (a *Actor) removeCommandKnown() bool {
	if a.pendingRemove || (a.operation != nil && a.operation.Kind == "remove") {
		return true
	}
	for _, c := range a.queue {
		if c.Kind == "remove" {
			return true
		}
	}
	// A fetch can arrive while this actor waits for native or room I/O.
	// Account for that mailbox notice before acting on the eventual 409.
	a.inboxMu.Lock()
	defer a.inboxMu.Unlock()
	for _, input := range a.inbox {
		e := input.event
		if e.PendingList != nil && e.PendingList.RemoveKnown {
			return true
		}
		if e.Command != nil && e.Command.Kind == "remove" {
			return true
		}
	}
	return false
}
