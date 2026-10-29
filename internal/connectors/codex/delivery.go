package codex

import (
	"bytes"
	"context"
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

type codexWakeReporter interface {
	ReportWake(context.Context, string, string, string) error
}

func reportCodexWake(source any, ctx context.Context, wake connectorchat.MailboxWake, stage, reason string) {
	if reporter, ok := source.(codexWakeReporter); ok {
		_ = reporter.ReportWake(connectorchat.Passive(ctx), wake.WakeID, stage, reason)
	}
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
	defer func() { cancel(); <-done }()
	ticker := time.NewTicker(nativeActivityPollInterval)
	defer ticker.Stop()
	var normal, priority *pendingCodexWake
	// The failed-turn episode ends with this loop: a lifetime end or the connector stopping leaves no timer behind.
	// The Pause fence does not end the loop; it suspends starts (see onResetWake and attemptWakeStart).
	room.episode.reset()
	room.fenceActive, room.fenceFresh = false, false
	defer room.episode.reset()
	wakeArrived := false
	for {
		if ctx.Err() != nil {
			return
		}
		room.refreshNativeActivity(ctx)
		if room.attemptWakeStart(ctx, wakeArrived) {
			// The attempt's line renders the whole mailbox, so it covers every waiting hint.
			normal, priority = nil, nil
		}
		room.fenceFresh = false
		wakeArrived = false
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
		case wake, ok := <-wakes:
			if !ok {
				return
			}
			// A new hint replaces the pending summary and gets a fresh steer
			// attempt. It can represent newly admitted priority mail or a
			// reminder, not a replay of the previously refused native call.
			wakeArrived = true
			if wake.Reason == "reset" && room.managedDriver != nil {
				room.onResetWake(ctx)
			}
			pending := &pendingCodexWake{wake: wake}
			room.traceWake(pending, "received", "")
			reportCodexWake(source, ctx, wake, "received", "native_accepted")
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
	return room.submitMailboxWakeFrom(ctx, pending, room)
}

func (room *localRoom) submitMailboxWakeFrom(ctx context.Context, pending *pendingCodexWake, member connectorchat.OwnMemberReader) bool {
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
			outcome := room.queueHint(ctx, text)
			room.traceWake(pending, "queue_result", outcome.state)
			room.reportNativeWake(ctx, wake, outcome)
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
		if outcome.state == "failed" {
			// A refused steer has no native effect and this hint remains pending
			// for the idle-start boundary. It is not a terminal wake outcome.
			return false
		}
		room.reportNativeWake(ctx, wake, outcome)
		return true
	}
	if activity != "idle" {
		room.traceWakeDeferred(pending)
		return false
	}
	prompt := connectorchat.PrepareWakeFrom(ctx, room.Room, wake)
	text, current := prompt.Summary, prompt.Summary != "Teamup: 0 unread."
	if prompt.Content != "" {
		text = prompt.Content
	}
	if ctx.Err() != nil || !room.IsCurrentSession(wake.Generation) {
		room.traceWake(pending, "dropped_retired", "")
		return true
	}
	if connectorchat.MailPaused(member) {
		return true
	}
	if !current {
		return true
	}
	inputID, err := identity.Generate("inp")
	if err != nil {
		return true
	}
	pending.atIdle = true
	room.traceWake(pending, "start_attempt", "")
	if ctx.Err() != nil || !room.IsCurrentSession(wake.Generation) {
		room.traceWake(pending, "dropped_retired", "")
		return true
	}
	outcome := runNativeManaged(ctx, room.managedDriver, StartTurnMethodID, inputID, text)
	room.traceWake(pending, "start_result", outcome.state)
	room.reportNativeWake(ctx, wake, outcome)
	return true
}

func (room *localRoom) reportNativeWake(ctx context.Context, wake connectorchat.MailboxWake, outcome nativeQueueOutcome) {
	stage, reason := outcome.state, "native_result_unknown"
	if stage == "succeeded" {
		reason = "native_accepted"
	} else if stage == "failed" {
		reason = "native_not_executed"
	} else {
		stage = "uncertain"
	}
	reportCodexWake(room.Room, ctx, wake, stage, reason)
}

func (room *localRoom) traceWake(pending *pendingCodexWake, stage, outcome string) {
	wake := pending.wake
	waketrace.Emit(waketrace.Record{ProjectRoot: wake.ProjectRoot, Component: "codex", Stage: stage, MemberID: wake.MemberID, SessionID: wake.SessionID,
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
	if !room.lastStatusRefresh.IsZero() && room.now().Sub(room.lastStatusRefresh) < 5*time.Second {
		return
	}
	room.lastStatusRefresh = room.now()
	response, err := room.queryStatus(ctx)
	observation := room.observationOf(response, err)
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
	room.lastObservation = observation
	room.applyObservation(ctx, observation)
}

func (room *localRoom) queryStatus(ctx context.Context) (ManagedDriverResponse, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return room.managedDriver.Execute(probeCtx, "codex/status", "", "")
}

// observationOf reduces a status answer to idle, busy, failed or unknown. Only an answer about this thread counts.
func (room *localRoom) observationOf(response ManagedDriverResponse, err error) nativeObservation {
	observation := nativeObservation{status: "unknown", at: room.now()}
	if err != nil || response.NativeThreadID != room.subject || response.Outcome != "succeeded" {
		return observation
	}
	observed, parseErr := time.Parse(time.RFC3339Nano, response.ObservedAt)
	switch {
	case response.Status == "failed" && parseErr == nil:
		observation.status, observation.failureID, observation.kind = "failed", response.FailedTurnID, response.Code
	case (response.Status == "idle" || response.Status == "busy") && parseErr == nil:
		observation.status, observation.evidence = response.Status, &observed
	}
	return observation
}

// readObservation reads the status once more, for the one re-read a refused start allows.
func (room *localRoom) readObservation(ctx context.Context) nativeObservation {
	response, err := room.queryStatus(ctx)
	return room.observationOf(response, err)
}

// applyObservation feeds a read to the failed-turn episode and publishes what the member shows.
func (room *localRoom) applyObservation(ctx context.Context, observation nativeObservation) {
	wasNone := room.episode.state == episodeNone
	room.episode.observe(observation, room.now(), room.retryDelay)
	if wasNone && room.episode.state == episodeWaiting && room.fenceActive {
		// Learned from a registration or reset wake while the fence was active: no timer until it is released.
		room.episode.suspend()
	}
	switch {
	case room.episode.state == episodeWaiting:
		room.publishActivity(ctx, room.episode.activity())
	case room.episode.state == episodeAttempting && observation.status == "unknown":
		// The attempt is still settling: keep showing busy rather than a guess.
	case observation.status == "idle" || observation.status == "busy":
		room.publishActivity(ctx, nativeActivity{Status: observation.status, ObservedAt: observation.evidence})
	default:
		room.publishActivity(ctx, nativeActivity{Status: "unknown"})
	}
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
