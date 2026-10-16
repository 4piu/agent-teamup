package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/waketrace"
)

const (
	queueCommandTimeout = 15 * time.Second
	maximumQueueOutput  = 8 << 10
)

const SteerSuccessBoundary = "Codex accepted the content-free wake-up for the manager-owned active turn; no mailbox read is claimed."
const StartTurnSuccessBoundary = "Codex started a turn with the content-free wake-up on the manager-owned thread; no mailbox read is claimed."

type nativeActivity = localroom.AgentStatus

type codexWakeSource interface {
	NextMailboxWake(context.Context) (connectorchat.MailboxWake, error)
}

type pendingCodexWake struct {
	wake       connectorchat.MailboxWake
	steerTried bool
	// atIdle is set when the hint was submitted as idle-time work (a BYOC
	// queue or a managed start), which renders the whole current mailbox.
	atIdle   bool
	deferred bool // diagnostic is emitted once, never on each activity poll
}

func (room *localRoom) wakes(ctx context.Context) {
	room.mailboxWakes(ctx, room.Room)
}

// Decision: submit repeatable, content-free hints, never delivery content or
// receipts. Serves: the mailbox is the durable source and only the agent can
// acknowledge its entries. Evidence: queue addresses a BYOC thread without
// starting an idle turn; the managed driver has separate start and steer
// methods. Alternative: push full inputs and recover uncertain native effects.
// Cost: a lost hint needs another trigger or reminder; BYOC remains queue-only.
func (room *localRoom) mailboxWakes(parent context.Context, source codexWakeSource) {
	ctx, cancel := context.WithCancel(connectorchat.Passive(parent))
	wakes := make(chan connectorchat.MailboxWake)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(wakes)
		for {
			wake, err := source.NextMailboxWake(ctx)
			if err != nil {
				return
			}
			select {
			case wakes <- wake:
			case <-ctx.Done():
				return
			}
		}
	}()
	policyDone := make(chan struct{})
	var policyChanges <-chan *connectorchat.PresentedRoomInstructions
	if policySource, ok := source.(interface {
		WaitRoomInstructionsChange(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	}); ok {
		changes := make(chan *connectorchat.PresentedRoomInstructions)
		policyChanges = changes
		go func() {
			defer close(policyDone)
			for {
				shown, err := policySource.WaitRoomInstructionsChange(ctx)
				if err != nil {
					return
				}
				select {
				case changes <- shown:
				case <-ctx.Done():
					return
				}
			}
		}()
	} else {
		close(policyDone)
	}
	defer func() { cancel(); <-done; <-policyDone }()
	ticker := time.NewTicker(nativeActivityPollInterval)
	defer ticker.Stop()
	var normal, priority *pendingCodexWake
	var policy *connectorchat.PresentedRoomInstructions
	for {
		if ctx.Err() != nil {
			return
		}
		room.refreshNativeActivity(ctx)
		if policy != nil {
			room.submitRoomPolicyHint(ctx, policy)
			policy = nil
		}
		if normal != nil && !room.IsCurrentSession(normal.wake.Generation) {
			normal = nil
		}
		if priority != nil && !room.IsCurrentSession(priority.wake.Generation) {
			priority = nil
		}
		// Priority can overtake an outstanding normal hint while a managed
		// worker is busy. A failed steer waits for idle rather than spinning.
		pending := priority
		if pending == nil {
			pending = normal
		}
		if pending != nil && room.submitMailboxWake(ctx, pending) {
			// An idle-time line rendered the whole mailbox, so it covers the
			// other waiting hint. A steer into a busy turn does not: the
			// normal hint still waits for idle and re-reads the mailbox then.
			if pending.atIdle || pending == normal {
				normal, priority = nil, nil
			} else {
				priority = nil
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case policy = <-policyChanges:
		case wake, ok := <-wakes:
			if !ok {
				return
			}
			// A new hint replaces the pending summary and gets a fresh steer
			// attempt. It can represent newly admitted priority mail or a
			// reminder, not a replay of the previously refused native call.
			pending := &pendingCodexWake{wake: wake}
			room.traceWake(pending, "received", "")
			if wake.Kind == "priority" {
				priority = pending
			} else {
				normal = pending
			}
		}
	}
}

// submitMailboxWake reports whether this hint is spent. Accepted and
// uncertain native calls both spend it, without changing any mailbox entry.
// A definite refused steer can wait for an idle-start boundary.
func (room *localRoom) submitMailboxWake(ctx context.Context, pending *pendingCodexWake) bool {
	wake := pending.wake
	if ctx.Err() != nil || !room.IsCurrentSession(wake.Generation) {
		room.traceWake(pending, "dropped_retired", "")
		return true
	}
	activity := room.nativeActivity.Status
	if room.managedDriver == nil {
		// A queued submission runs only after the active turn, so a hint
		// queued now would announce mail the agent may have read by then.
		if activity == "busy" {
			room.traceWakeDeferred(pending)
			return false
		}
		text, current := room.currentMailboxLine(ctx, wake)
		if current {
			pending.atIdle = true
			room.traceWake(pending, "queue_attempt", "")
			outcome := runNativeQueue(ctx, room.codexBinary, room.subject, text)
			room.traceWake(pending, "queue_result", outcome.state)
		}
		return true
	}
	if activity == "busy" && wake.Kind == "priority" && !pending.steerTried {
		pending.steerTried = true
		text, current := room.currentMailboxLine(ctx, wake)
		if !current {
			return true
		}
		inputID, err := identity.Generate("inp")
		if err != nil {
			return true
		}
		room.traceWake(pending, "steer_attempt", "")
		outcome := runNativeManaged(ctx, room.managedDriver, SteerMethodID, inputID, text)
		room.traceWake(pending, "steer_result", outcome.state)
		return outcome.state != "failed"
	}
	if activity != "idle" {
		room.traceWakeDeferred(pending)
		return false
	}
	text, current := room.currentMailboxLine(ctx, wake)
	if !current {
		return true
	}
	inputID, err := identity.Generate("inp")
	if err != nil {
		return true
	}
	pending.atIdle = true
	room.traceWake(pending, "start_attempt", "")
	outcome := runNativeManaged(ctx, room.managedDriver, StartTurnMethodID, inputID, text)
	room.traceWake(pending, "start_result", outcome.state)
	return true
}

func (room *localRoom) traceWake(pending *pendingCodexWake, stage, outcome string) {
	wake := pending.wake
	waketrace.Emit(waketrace.Record{Component: "codex", Stage: stage, MemberID: wake.MemberID, SessionID: wake.SessionID,
		NativeThread: room.subject, Generation: wake.Generation, Kind: wake.Kind, Reason: wake.Reason,
		UnreadTotal: wake.UnreadTotal, UnreadPriority: wake.UnreadPriority, Outcome: outcome})
}

func (room *localRoom) traceWakeDeferred(pending *pendingCodexWake) {
	if !pending.deferred {
		pending.deferred = true
		room.traceWake(pending, "deferred", "")
	}
}

// currentMailboxLine renders the mailbox as it is now, not as it was when the
// hint was admitted, and reports false when nothing is left unread or the
// session retired meanwhile. A failed observation keeps the hint's summary.
//
// Decision: re-read the passive summary at the native boundary. Serves: a
// hint that waited behind a turn neither announces mail the agent already
// read nor a stale count. Evidence: Codex reported "a notification but no new
// mail" after queued hints ran behind turns that had read the inbox.
// Alternative: trust the admission-time summary. Cost: one passive summary GET
// per submitted hint; it does not mark the inbox read or acknowledge anything.
func (room *localRoom) currentMailboxLine(ctx context.Context, wake connectorchat.MailboxWake) (string, bool) {
	summary := wake.MailboxSummary
	if fresh, err := room.MailboxSummary(ctx); err == nil {
		summary = fresh
	}
	// The session can retire during the read; only a current one wakes.
	if ctx.Err() != nil || !room.IsCurrentSession(wake.Generation) {
		room.traceWake(&pendingCodexWake{wake: wake}, "dropped_retired", "")
		return "", false
	}
	if summary.UnreadTotal == 0 {
		room.traceWake(&pendingCodexWake{wake: wake}, "dropped_empty", "")
		return "", false
	}
	return connectorchat.FormatMailboxSummary(summary), true
}

func (room *localRoom) refreshNativeActivity(ctx context.Context) {
	if room.managedDriver == nil {
		room.refreshRolloutActivity(ctx)
		return
	}
	if !room.lastStatusRefresh.IsZero() && time.Since(room.lastStatusRefresh) < 5*time.Second {
		return
	}
	room.lastStatusRefresh = time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	response, err := room.managedDriver.Execute(probeCtx, "codex/status", "", "")
	cancel()
	status := nativeActivity{Status: "unknown"}
	if err == nil && response.NativeThreadID == room.subject && response.Outcome == "succeeded" && (response.Status == "idle" || response.Status == "busy") {
		if observed, parseErr := time.Parse(time.RFC3339Nano, response.ObservedAt); parseErr == nil {
			status.Status, status.ObservedAt = response.Status, &observed
		}
	}
	// Runtime is independent of the activity query, including an unknown or
	// unchanged activity. The decoder isolates bad telemetry before publication.
	readOrDecodeErr := err
	var runtimePublicationErr error
	if err == nil && response.NativeThreadID == room.subject && response.Outcome == "succeeded" {
		patch, decodeErr := decodeManagedRuntime(response.Runtime)
		readOrDecodeErr = decodeErr
		if !patch.Empty() {
			runtimeCtx, cancelRuntime := context.WithTimeout(connectorchat.Passive(ctx), localRequestTimeout)
			runtimePublicationErr = room.UpdateRuntime(runtimeCtx, patch)
			cancelRuntime()
		}
	}
	reportManagedRuntimeAttempt(readOrDecodeErr, runtimePublicationErr)
	room.nativeActivity = status
	publishCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), localRequestTimeout)
	_ = room.UpdateStatus(publishCtx, status)
	cancel()
}

// refreshRolloutActivity publishes BYOC activity observed in the thread's
// native rollout. The observer is per room, so it restarts with a fresh
// startup scan only when the room itself is recreated.
func (room *localRoom) refreshRolloutActivity(ctx context.Context) {
	if room.rollout == nil {
		room.rollout = newRolloutObserver(room.subject)
	}
	// One request budget bounds the entire telemetry scan. Even after a
	// transport failure localroom retains accepted observations for heartbeat.
	runtimeCtx, cancelRuntime := context.WithTimeout(connectorchat.Passive(ctx), localRequestTimeout)
	defer cancelRuntime()
	room.rollout.publishRuntime = func(patch connectorchat.RuntimePatch) error { return room.UpdateRuntime(runtimeCtx, patch) }
	room.rollout.runtimeError = room.reportRuntimeError
	status, changed := room.rollout.poll(time.Now())
	room.nativeActivity = status
	if !changed {
		return
	}
	publishCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), localRequestTimeout)
	_ = room.UpdateStatus(publishCtx, room.rollout.display)
	cancel()
}

type nativeQueueOutcome struct {
	state, code, summary, submissionID, activeTurnID, nativeTurnID, nativeThreadID string
}

func runNativeManaged(ctx context.Context, driver ManagedDriver, methodID, wakeID, message string) nativeQueueOutcome {
	response, err := driver.Execute(ctx, methodID, wakeID, message)
	if err != nil {
		var failure *ManagedDriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return nativeQueueOutcome{state: "failed", code: "native_not_executed", summary: "The managed Codex driver was unavailable before native execution."}
		}
		return nativeQueueOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "Codex may have accepted the managed message, but its exact native receipt was unavailable."}
	}
	switch response.Outcome {
	case "succeeded":
		if response.ActiveTurnID != "" && response.NativeThreadID != "" && response.Code == "" && response.Summary == "" {
			switch {
			case methodID == SteerMethodID && response.ReceiptState == "steered":
				return nativeQueueOutcome{state: "succeeded", code: "native_turn_steered", summary: "Codex accepted the wake-up for the bound active turn.", activeTurnID: response.ActiveTurnID, nativeThreadID: response.NativeThreadID}
			case methodID == StartTurnMethodID && response.ReceiptState == "turn_started":
				return nativeQueueOutcome{state: "succeeded", code: "native_turn_started", summary: "Codex started a new turn with the wake-up on the bound thread.", nativeTurnID: response.ActiveTurnID, nativeThreadID: response.NativeThreadID}
			}
		}
	case "failed", "outcome_unknown":
		if response.Code != "" && response.Summary != "" && response.ReceiptState == "" && response.ActiveTurnID == "" {
			return nativeQueueOutcome{state: response.Outcome, code: response.Code, summary: response.Summary}
		}
	}
	return nativeQueueOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "The Codex managed driver returned an invalid receipt after native execution may have begun."}
}

func runNativeQueue(parent context.Context, binary, subject, message string) nativeQueueOutcome {
	ctx, cancel := context.WithTimeout(parent, queueCommandTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "queue", "--thread", subject, "--message", message)
	stdout, stderr := &cappedBuffer{limit: maximumQueueOutput}, &cappedBuffer{limit: maximumQueueOutput}
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Start(); err != nil {
		if errors.Is(err, syscall.E2BIG) {
			return nativeQueueOutcome{state: "failed", code: "wake_too_large", summary: "The wake-up exceeds this operating system's command argument limit. Nothing was submitted."}
		}
		return nativeQueueOutcome{
			state: "failed", code: "native_not_started",
			summary: "The Codex queue process could not start; no native queue effect occurred.",
		}
	}
	if err := command.Wait(); err != nil {
		return nativeQueueOutcome{
			state: "outcome_unknown", code: "native_result_unknown",
			summary: "The Codex queue process did not return recognized success after starting; enqueue may have occurred.",
		}
	}
	if stdout.overflow || stderr.overflow {
		return nativeQueueOutcome{
			state: "outcome_unknown", code: "native_result_unknown",
			summary: "The Codex queue process produced an oversized response after starting; enqueue may have occurred.",
		}
	}
	submissionID, ok := parseQueueSuccess(stdout.String(), subject)
	if !ok {
		return nativeQueueOutcome{
			state: "outcome_unknown", code: "native_result_unknown",
			summary: "The Codex queue process exited successfully without a recognized receipt; enqueue may have occurred.",
		}
	}
	return nativeQueueOutcome{
		state: "succeeded", code: "native_queue_accepted",
		summary: "Codex accepted one queued wake-up for the bound thread; reading is not implied.", submissionID: submissionID,
	}
}

func parseQueueSuccess(output, subject string) (string, bool) {
	prefix, suffix := "Queued message ", " for thread "+subject+".\n"
	if !strings.HasPrefix(output, prefix) || !strings.HasSuffix(output, suffix) {
		return "", false
	}
	identifier := strings.TrimSuffix(strings.TrimPrefix(output, prefix), suffix)
	if identifier == "" || len(identifier) > 256 || strings.ContainsAny(identifier, " \t\r\n") {
		return "", false
	}
	return identifier, true
}

type cappedBuffer struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
}

func (buffer *cappedBuffer) Write(data []byte) (int, error) {
	written := len(data)
	remaining := buffer.limit - buffer.buffer.Len()
	if remaining > 0 {
		if len(data) > remaining {
			_, _ = buffer.buffer.Write(data[:remaining])
		} else {
			_, _ = buffer.buffer.Write(data)
		}
	}
	if len(data) > remaining {
		buffer.overflow = true
	}
	return written, nil
}

func (buffer *cappedBuffer) String() string { return buffer.buffer.String() }

const roomPolicyHintText = "Teamup room instructions changed; call read_instructions with room:true."

type roomPolicyHintKey struct {
	roomID     string
	revision   int64
	generation uint64
}

// Decision: handle local policy signals in the one admitted native wake loop.
// Serves: idle awareness without fabricated unread mail or a second native
// owner. Evidence: that loop owns activity and joins readers on Close.
// Alternatives: busy steering or a separate polling worker. Cost: one last
// opportunity tuple; busy/offline/uncertain hints are not retried, while the
// full body remains pending for ordinary results or resynchronization.
func (room *localRoom) submitRoomPolicyHint(ctx context.Context, shown *connectorchat.PresentedRoomInstructions) {
	if shown == nil || ctx.Err() != nil || !room.IsCurrentRoomInstructions(shown) {
		return
	}
	key := roomPolicyHintKey{roomID: shown.Instructions.RoomID, revision: shown.Instructions.Revision, generation: shown.SessionGeneration}
	if key == room.lastPolicyHint {
		return
	}
	room.lastPolicyHint = key
	if room.nativeActivity.Status != "idle" || !room.roomPolicyHintAdmitted(ctx, shown) {
		return
	}
	if room.managedDriver == nil {
		// Queue acceptance is not a promise to start an idle BYOC turn.
		_ = runNativeQueue(ctx, room.codexBinary, room.subject, roomPolicyHintText)
		return
	}
	inputID, err := identity.Generate("inp")
	if err != nil {
		return
	}
	_ = runNativeManaged(ctx, room.managedDriver, StartTurnMethodID, inputID, roomPolicyHintText)
	// A start may have taken effect. Another native action must await a fresh
	// observation through the existing activity refresh, not reuse this idle.
	room.nativeActivity.Status = "unknown"
}

// roomPolicyHintAdmitted checks the core's Pause/current-member projection with
// passive intent. A successful read is not a policy presentation. The session
// or policy may change during I/O, so both are checked again after the read.
func (room *localRoom) roomPolicyHintAdmitted(parent context.Context, shown *connectorchat.PresentedRoomInstructions) bool {
	ctx, cancel := context.WithTimeout(connectorchat.Passive(parent), localRequestTimeout)
	defer cancel()
	document, err := room.Snapshot(ctx)
	if err != nil {
		return false
	}
	data, err := json.Marshal(document["members"])
	if err != nil {
		return false
	}
	var members []connectorchat.Member
	if json.Unmarshal(data, &members) != nil {
		return false
	}
	attachment := room.Attachment()
	count := 0
	allowed := false
	for _, member := range members {
		if member.ID != attachment.MemberID {
			continue
		}
		count++
		allowed = member.AuthorityEpoch == attachment.AuthorityEpoch && member.Kind == "agent" && member.Membership == "active" && member.Presence == "online" && !member.DeliveryPaused && member.Activity != nil && member.Activity.Status == "idle" && !member.Activity.Historical && member.Activity.ObservedAt != nil
	}
	return count == 1 && allowed && ctx.Err() == nil && room.nativeActivity.Status == "idle" && room.IsCurrentRoomInstructions(shown)
}
