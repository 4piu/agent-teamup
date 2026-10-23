package claude

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/waketrace"
)

// WakeTarget hands Claude one content-free wake-up line. The agent then reads
// its mailbox with its own tools; nothing here waits for a receipt, and a
// lost wake-up is repaired by the server's next reset or reminder. A wake-up
// the target did not queue is reported once, never retried here.
type WakeTarget interface {
	Wake(context.Context, string) error
}

type wakePromptTarget interface {
	WakePrompt(context.Context, connectorchat.WakePrompt) error
}

type wakeSource interface {
	NextMailboxWake(context.Context) (connectorchat.MailboxWake, error)
	IsCurrentSession(uint64) bool
}

type wakeReporter interface {
	ReportWake(context.Context, string, string, string) error
}

func reportWake(source any, ctx context.Context, wake connectorchat.MailboxWake, stage, reason string) {
	if reporter, ok := source.(wakeReporter); ok {
		_ = reporter.ReportWake(connectorchat.Passive(ctx), wake.WakeID, stage, reason)
	}
}

// runWakes submits each wake-up of the room's current session until the room
// or ctx ends. A wake-up from a replaced session is dropped before it reaches
// Claude. Each wake-up Claude did not queue is written once to diagnostics.
func runWakes(ctx context.Context, source wakeSource, target WakeTarget, diagnostics io.Writer) {
	// Waking is background work: it never starts the server.
	ctx = connectorchat.Passive(ctx)
	ctx, cancel := context.WithCancel(ctx)
	var readers sync.WaitGroup
	wakes := make(chan connectorchat.MailboxWake)
	readers.Add(1)
	go func() {
		defer readers.Done()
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
	defer func() { cancel(); readers.Wait() }()
	for {
		var wake connectorchat.MailboxWake
		select {
		case <-ctx.Done():
			return
		case next, ok := <-wakes:
			if !ok {
				return
			}
			wake = next
		}
		traceWake(wake, "received", "")
		reportWake(source, ctx, wake, "received", "native_accepted")
		if !source.IsCurrentSession(wake.Generation) {
			traceWake(wake, "dropped_not_current", "")
			continue
		}
		// The session can retire during the summary read, so currency is
		// checked again right before the wake-up enters Claude.
		prompt, unread := currentMailboxPrompt(ctx, source, wake)
		if !unread {
			traceWake(wake, "dropped_no_unread", "")
			continue
		}
		if ctx.Err() != nil || !source.IsCurrentSession(wake.Generation) {
			traceWake(wake, "dropped_not_current", "")
			continue
		}
		if fence, ok := source.(interface {
			DeliveryFenceState(context.Context) (string, error)
		}); ok {
			state, err := fence.DeliveryFenceState(ctx)
			if err != nil || state != "released" {
				continue
			}
		}
		if ctx.Err() != nil || !source.IsCurrentSession(wake.Generation) {
			traceWake(wake, "dropped_not_current", "")
			continue
		}
		var err error
		if receiver, ok := target.(wakePromptTarget); ok {
			err = receiver.WakePrompt(ctx, prompt)
		} else {
			err = target.Wake(ctx, prompt.Summary)
		}
		if err != nil {
			reportWakeFailure(ctx, wake, err, diagnostics)
			stage, reason := "uncertain", "native_result_unknown"
			if definiteWakeFailure(err) {
				stage, reason = "failed", "native_refused"
			}
			reportWake(source, ctx, wake, stage, reason)
			continue
		}
		traceWake(wake, "wake_queued", "")
		reportWake(source, ctx, wake, "succeeded", "native_accepted")
	}
}

// traceWake records one Claude wake-up stage when TEAMUP_WAKE_TRACE=1. It
// carries IDs and counts only, never the mailbox line.
func traceWake(wake connectorchat.MailboxWake, stage, outcome string) {
	waketrace.Emit(waketrace.Record{ProjectRoot: wake.ProjectRoot, Component: "claude", Stage: stage, MemberID: wake.MemberID, SessionID: wake.SessionID,
		Generation: wake.Generation, Kind: wake.Kind, Reason: wake.Reason,
		UnreadTotal: wake.UnreadTotal, UnreadPriority: wake.UnreadPriority, Outcome: outcome})
}

// reportWakeFailure records a wake-up Claude did not confirm, once. Only a
// definite refusal claims the wake-up was not queued; a lost answer may have
// queued it, so it is reported as uncertain and says nothing about the mail.
func reportWakeFailure(ctx context.Context, wake connectorchat.MailboxWake, err error, diagnostics io.Writer) {
	failure := wakeFailure(err)
	stage, line := "wake_uncertain", "teamup: a Claude wake-up may not have been queued (outcome unknown: %s)\n"
	if definiteWakeFailure(err) {
		stage, line = "wake_failed", "teamup: a Claude wake-up was not queued (%s); the mail stays unread\n"
	}
	traceWake(wake, stage, failure)
	if diagnostics != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintf(diagnostics, line, failure)
	}
}

// definiteWakeFailure reports whether the wake-up certainly did not reach
// Claude: the driver refused it, or the request failed before any effect.
func definiteWakeFailure(err error) bool {
	var refused *wakeRefusedError
	if errors.As(err, &refused) {
		return refused.outcome == "failed"
	}
	var driver *DriverError
	return errors.As(err, &driver) && driver.DefiniteNoEffect
}

// wakeFailure names a failed wake-up by its driver code or failed operation.
func wakeFailure(err error) string {
	var refused *wakeRefusedError
	if errors.As(err, &refused) {
		return refused.outcome + ":" + refused.code
	}
	var driver *DriverError
	if errors.As(err, &driver) {
		return "driver_error:" + driver.Operation
	}
	return "error"
}

// currentMailboxLine renders the mailbox as it is at submission and reports
// false when nothing is left unread. A room without a summary reader, or a
// failed read, keeps the hint's own summary.
//
// Decision: re-read the passive summary before each wake-up. Serves: a hint
// that waited behind earlier ones neither announces mail the agent already
// read nor a stale count. Evidence: agents saw "1 unread", "2 unread", ...
// lines after reading the inbox, and "a notification but no new mail".
// Alternative: trust the admission-time summary. Cost: one passive summary
// GET per wake-up; it does not mark the inbox read or acknowledge anything.
func currentMailboxLine(ctx context.Context, source any, wake connectorchat.MailboxWake) (string, bool) {
	prompt, unread := currentMailboxPrompt(ctx, source, wake)
	return prompt.Summary, unread
}

func currentMailboxPrompt(ctx context.Context, source any, wake connectorchat.MailboxWake) (connectorchat.WakePrompt, bool) {
	if reader, ok := source.(interface {
		PrepareWakePrompt(context.Context, connectorchat.MailboxWake) connectorchat.WakePrompt
	}); ok {
		prompt := reader.PrepareWakePrompt(ctx, wake)
		return prompt, prompt.Summary != "Teamup: 0 unread."
	}
	summary := wake.MailboxSummary
	if reader, ok := source.(interface {
		MailboxSummary(context.Context) (connectorchat.MailboxSummary, error)
	}); ok {
		if fresh, err := reader.MailboxSummary(ctx); err == nil {
			summary = fresh
		}
	}
	if summary.UnreadTotal == 0 {
		return connectorchat.WakePrompt{}, false
	}
	return connectorchat.WakePrompt{Summary: connectorchat.FormatMailboxSummary(summary)}, true
}

// Wake queues the line in the managed Claude conversation. The driver protocol
// identifies every request by an input ID; each wake-up gets a fresh one.
func (client *DriverClient) Wake(ctx context.Context, text string) error {
	inputID, err := identity.Generate("inp")
	if err != nil {
		return err
	}
	response, err := client.Execute(ctx, inputID, text)
	if err != nil {
		return err
	}
	if response.Outcome != "succeeded" {
		return &wakeRefusedError{outcome: response.Outcome, code: response.Code}
	}
	return nil
}

func (client *DriverClient) WakePrompt(ctx context.Context, prompt connectorchat.WakePrompt) error {
	return client.Wake(ctx, prompt.Summary)
}

// wakeRefusedError is a driver answer that did not queue the wake-up.
type wakeRefusedError struct{ outcome, code string }

func (err *wakeRefusedError) Error() string {
	return fmt.Sprintf("Claude driver did not queue the wake-up: %s (%s)", err.outcome, err.code)
}

var errNoWakeSource = errors.New("Claude room cannot receive mailbox wake-ups")
