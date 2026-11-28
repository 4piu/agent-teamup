package worker

import (
	"context"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"github.com/google/uuid"
)

var errLimitRetry = errors.New("limit resume will retry")

const limitResumeNote = "Your usage limit has reset. Carry on with the work you were doing when it stopped."

func limitResumeAt(now, reset time.Time, interval time.Duration) time.Time {
	at := now.Add(interval)
	if reset.After(now) && reset.Before(at) {
		return reset
	}
	return at
}
func (a *Actor) enterLimited(ctx context.Context, reset time.Time) error {
	interval := a.options.LimitRetryInterval()
	if interval <= 0 {
		return errors.New("invalid limit retry interval")
	}
	w := cloneWorker(a.worker)
	w.State, w.SubState, w.RecoveringSinceUS = "limited", nil, nil
	w.Reason = stringPtr(a.options.AppName + " reached its usage limit.")
	at := limitResumeAt(a.options.Now(), reset, interval).UTC().UnixMicro()
	w.ResumesAtUS = &at
	a.limitJoining = false
	a.limitFailureSince = time.Time{}
	a.startObservations = startObservations{}
	a.recoveryDelay = 0
	return a.write(ctx, w, a.operation)
}
func (a *Actor) limitedProcessGone(ctx context.Context, stop bool) error {
	if stop {
		if err := a.stopApp(ctx, a.subject()); err != nil {
			return err
		}
	}
	a.appEvents = nil
	a.joined = false
	a.joinedAt = time.Time{}
	a.joinAlarm.clear()
	a.limitJoining = false
	w := cloneWorker(a.worker)
	w.LaunchNonce = nil
	return a.write(ctx, w, a.operation)
}
func (a *Actor) resumeLimited(ctx context.Context) error {
	if a.worker.State != "limited" || a.limitJoining {
		return nil
	}
	if a.worker.LaunchNonce != nil {
		return a.landLimitNote(ctx)
	}
	nonce, err := a.startApp(ctx, cloneWorker(a.worker))
	if err != nil {
		if e := a.failLimitResume(ctx, err, true); e != nil {
			return e
		}
		return errLimitRetry
	}
	w := cloneWorker(a.worker)
	w.LaunchNonce = &nonce
	a.joined = false
	a.limitJoining = true
	return a.write(ctx, w, a.operation)
}
func (a *Actor) landLimitNote(ctx context.Context) error {
	// This request belongs only to the host. It never enters queued or calls
	// Landed, so Taken cannot settle a room delivery for it.
	if err := a.app.Land(ctx, uuid.NewString(), limitResumeNote); err != nil {
		if e := a.failLimitResume(ctx, err, false); e != nil {
			return e
		}
		return errLimitRetry
	}
	w := cloneWorker(a.worker)
	if a.limitJoining {
		a.recordSuccessfulStart(ctx, &w)
	}
	w.State, w.SubState, w.Reason, w.RecoveringSinceUS = "running", stringPtr("busy"), nil, nil
	a.limitJoining = false
	a.limitFailureSince = time.Time{}
	a.startObservations = startObservations{}
	a.recoveryDelay = 0
	return a.write(ctx, w, a.operation)
}
func limitWindows(windows []adapter.LimitWindow) []teamup.RuntimeLimitWindow {
	out := make([]teamup.RuntimeLimitWindow, 0, len(windows))
	for _, w := range windows {
		var label *string
		if w.BucketLabel != "" {
			label = stringPtr(w.BucketLabel)
		}
		var reset *time.Time
		if !w.ResetsAt.IsZero() {
			t := w.ResetsAt.UTC()
			reset = &t
		}
		out = append(out, teamup.RuntimeLimitWindow{BucketID: w.BucketID, BucketLabel: label, Slot: w.Slot, Kind: w.Kind, WindowMinutes: w.WindowMinutes, UsedPercent: w.UsedPercent, ResetsAt: reset, ObservedAt: w.ObservedAt.UTC(), Source: w.Source})
	}
	return out
}

// Before the note lands, limited itself is the durable promise to resume.
// A recoverable failure that can still be retried advances the stored deadline.
func (a *Actor) failLimitResume(ctx context.Context, cause error, failedStart bool) error {
	if err := a.stopApp(ctx, a.subject()); err != nil {
		if failedStart {
			a.logNativeStartFailure(cause)
		}
		return err
	}
	a.appEvents = nil
	a.joined = false
	a.joinedAt = time.Time{}
	a.joinAlarm.clear()
	a.limitJoining = false
	if cause != nil && a.app.Classify(cause) != adapter.Recoverable {
		if failedStart {
			return a.failAppStart(ctx, cause)
		}
		return a.loseApp(ctx, cause)
	}
	w := cloneWorker(a.worker)
	w.LaunchNonce = nil
	if failedStart {
		if reason := a.missingStartModelReason(ctx, value(w.Model)); reason != "" {
			a.logStartFailure(modelUnavailable, cause)
			w.State, w.Reason = "needs_you", &reason
			return a.write(ctx, w, a.operation)
		}
		a.logStartFailure(recoverable, cause)
	}
	now := a.options.Now()
	if a.limitFailureSince.IsZero() {
		a.limitFailureSince = now
	}
	a.recoveryDelay = nextRecoveryDelay(a.recoveryDelay)
	at := now.Add(a.recoveryDelay).UTC().UnixMicro()
	w.ResumesAtUS = &at
	if text := recoveryWarning("recovering", a.options.AppName, a.limitFailureSince, now, a.options.RecoveryWarning()); text != "" {
		w.Reason = &text
	}
	return a.write(ctx, w, a.operation)
}
