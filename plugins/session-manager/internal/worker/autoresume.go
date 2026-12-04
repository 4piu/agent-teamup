package worker

import (
	"context"
	"errors"
	"time"

	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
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
	if a.options.LimitResumePolicy() == settings.LimitResumeNever {
		w.ResumesAtUS = nil
	}
	a.limitMailWaiting = false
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
func (a *Actor) automaticLimitResume(ctx context.Context) error {
	if a.worker.ResumesAtUS == nil {
		return nil
	}
	policy := a.options.LimitResumePolicy()
	if policy == settings.LimitResumeAlways || policy == settings.LimitResumeWithMail && a.limitMailWaiting {
		return a.resumeLimited(ctx)
	}
	w := cloneWorker(a.worker)
	w.ResumesAtUS = nil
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
		if _, missing := err.(missingFolderError); missing {
			return a.failAppStart(ctx, err)
		}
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
