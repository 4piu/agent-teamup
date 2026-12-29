package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

// Timers are inputs to the owning actor, never another state writer. Clearing
// an alarm removes its channel from select as well as stopping its timer: an
// already queued firing cannot mutate a later launch or recovery cycle.
type actorAlarm struct {
	fire <-chan time.Time
	stop func()
	at   time.Time
}

func (t *actorAlarm) clear() {
	if t.stop != nil {
		t.stop()
	}
	*t = actorAlarm{}
}
func (a *Actor) alarm(t *actorAlarm, at time.Time) {
	if t.fire != nil && t.at.Equal(at) {
		return
	}
	t.clear()
	t.fire, t.stop = a.options.Timer(at.Sub(a.options.Now()))
	t.at = at
}
func (a *Actor) cancelTimers() {
	a.activityAlarm.clear()
	a.contextAlarm.clear()
	a.joinAlarm.clear()
	a.recoveryAlarm.clear()
	a.warningAlarm.clear()
	a.limitAlarm.clear()
}

// The native dependency must honor this context. Native Launch does not use
// CommandContext: expiry of the start bound must not kill a successful launch.
// The separate join timer starts only after Start/Attach has returned.
func (a *Actor) startApp(ctx context.Context, w WorkerRecord) (string, error) {
	info, statErr := os.Stat(w.Folder)
	if errors.Is(statErr, os.ErrNotExist) || errors.Is(statErr, syscall.ENOTDIR) || (statErr == nil && !info.IsDir()) {
		missing := missingFolderError(w.Folder)
		a.logStartFailure(folderMissing, missing)
		return "", missing
	}
	a.observeActivity(ctx, nil)
	a.resetContext()
	a.backgroundTasks = 0
	bound := a.options.JoinTimeout()
	if bound <= 0 {
		return "", errors.New("invalid worker start timeout")
	}
	start, cancel := context.WithTimeout(ctx, appStartTimeout)
	defer cancel()
	var nonce string
	var err error
	if a.options.StartApp != nil {
		nonce, err = a.options.StartApp(start, w)
	} else {
		var raw [32]byte
		if _, err = rand.Read(raw[:]); err != nil {
			return "", err
		}
		nonce = hex.EncodeToString(raw[:])
		var template map[string]json.RawMessage
		if err = json.Unmarshal(w.TemplateJSON, &template); err != nil {
			return "", err
		}
		var env []string
		if a.options.Environment != nil {
			env = a.options.Environment(w.MemberID, nonce)
		}
		env = append(env, "TEAMUP_MANAGED_SUBJECT="+value(w.SubjectNamespace)+":"+value(w.SubjectValue))
		a.appEvents, err = a.app.Start(start, adapter.Launch{Subject: adapter.Subject{Namespace: value(w.SubjectNamespace), Value: value(w.SubjectValue)}, Folder: w.Folder, Template: template, Model: value(w.Model), Effort: w.Effort, Autocompact: cloneInt64(w.Autocompact), Env: env, UsageFailure: a.options.UsageFailure, ReportProcess: a.captureAppProcess})
	}
	if err == nil {
		err = start.Err()
	}
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			stopErr := a.stopApp(ctx, a.subject())
			a.appEvents = nil
			return "", errors.Join(plainError(joinFailureText(bound)), err, stopErr)
		}
		return "", err
	}
	a.joinBound = bound
	a.launched = true
	a.launchedBy = ""
	if a.operation != nil && (a.operation.Kind == "start" || a.operation.Kind == "clear") {
		a.launchedBy = a.operation.CommandID
	}
	a.alarm(&a.joinAlarm, a.options.Now().Add(bound))
	return nonce, nil
}

var errPreJoinLinkLost = errors.New("managed link lost before joining the room")

// appQuitText is the failure text for an app that quit before the join: the
// class's own text when the app's evidence names a needs-you class, otherwise
// that the app quit while starting. It reports false for any other error.
func (a *Actor) appQuitText(err error) (string, bool) {
	var exit *adapter.AppExitError
	if !errors.As(err, &exit) {
		return "", false
	}
	if class, ok := startFailureClass(a.app.Classify(err)); ok && class != recoverable {
		if class == modelRefused {
			var refused *adapter.ModelRefusedError
			message := ""
			if errors.As(err, &refused) {
				message = refused.Message
			}
			return modelRefusedText(a.options.AppName, value(a.worker.Model), message), true
		}
		detail := ""
		var userAction *adapter.UserActionError
		if errors.As(err, &userAction) {
			detail = userAction.Text
		}
		if text, textErr := needsYouText(class, a.options.AppName, detail); textErr == nil {
			return text, true
		}
	}
	return a.options.AppName + " quit while starting. The details are in the host's log.", true
}

func (a *Actor) joinFailed(ctx context.Context, cause error) error {
	if a.worker.LaunchNonce == nil || a.joined || a.worker.RunSwitch != "run" {
		return nil
	}
	if a.worker.State == "limited" && a.limitJoining {
		if cause == nil {
			cause = plainError(joinFailureText(a.joinBound))
		}
		return a.failLimitResume(ctx, cause, true)
	}
	if err := a.stopApp(ctx, a.subject()); err != nil {
		return err
	}
	a.appEvents = nil
	a.joinAlarm.clear()
	kind := "recovery"
	committed := true
	if a.operation != nil && !a.resumeAfterJoin {
		kind = a.operation.Kind
		committed = a.operation.Commit.State == "committed"
	}
	action, err := failedJoin(kind, committed)
	if err != nil {
		return err
	}
	if cause == nil {
		cause = errors.New(joinFailureText(a.joinBound))
	}
	if action.undo {
		a.logNativeStartFailure(cause)
		if text, ok := a.appQuitText(cause); ok {
			return a.beginUndo(ctx, text)
		}
		return a.beginUndo(ctx, joinFailureText(a.joinBound))
	}
	if err = a.failAppStart(ctx, cause); err != nil {
		return err
	}
	if a.resumeAfterJoin {
		return a.failLostModelChange(ctx)
	}
	if action.outcome != "" {
		return a.complete(ctx, action.outcome, "", nil, false)
	}
	return nil
}

func (a *Actor) runBackground(ctx context.Context, join, recover bool) {
	var err error
	if join {
		err = a.joinFailed(ctx, nil)
	}
	if err == nil {
		err = a.handle(ctx, ActorEvent{RecoveryTick: recover})
	}
	if err == nil {
		err = a.refreshTimers(ctx)
	}
	if err != nil {
		// Retain autonomous I/O failures for the next service delivery/heartbeat;
		// never spin retrying a failed write or lose it in an unobserved goroutine.
		a.backgroundError = errors.Join(a.backgroundError, err)
		a.cancelTimers()
	}
}

// Recovery survives short-lived joins. Only a continuous healthy join ends
// the cycle, so brief app/link failures retain both its timestamp and backoff.
func (a *Actor) finishStableRecovery(ctx context.Context) error {
	w := a.worker
	if w.State != "running" || !a.joined || a.joinedAt.IsZero() || a.lostLinkNonce != "" || a.cycleSinceUS == nil {
		return nil
	}
	threshold := a.options.RecoveryWarning()
	if threshold <= 0 {
		return errors.New("invalid recovery warning threshold")
	}
	if a.options.Now().Before(a.joinedAt.Add(threshold)) {
		return nil
	}
	a.cycleSinceUS = nil
	a.startObservations = startObservations{}
	a.recoveryDelay = 0
	return nil
}

func (a *Actor) refreshTimers(ctx context.Context) error {
	if err := a.finishStableRecovery(ctx); err != nil {
		return err
	}
	w := a.worker
	if w.State == "limited" {
		a.recoveryAlarm.clear()
		a.warningAlarm.clear()
		if !a.limitFailureSince.IsZero() {
			threshold := a.options.RecoveryWarning()
			warning := recoveryWarning("recovering", a.options.AppName, a.limitFailureSince, a.options.Now(), threshold)
			if warning != "" && value(w.Reason) != warning {
				next := cloneWorker(w)
				next.Reason = &warning
				if err := a.write(ctx, next, a.operation); err != nil {
					return err
				}
			} else if warning == "" {
				a.alarm(&a.warningAlarm, a.limitFailureSince.Add(threshold).Add(time.Nanosecond))
			}
		}
		a.cycleSinceUS = nil
		if w.ResumesAtUS != nil && !a.limitJoining && a.operation == nil {
			a.alarm(&a.limitAlarm, time.UnixMicro(*w.ResumesAtUS))
		} else {
			a.limitAlarm.clear()
		}
		return nil
	}
	a.limitAlarm.clear()
	if w.RunSwitch != "run" || w.State == "stopped" || w.State == "needs_you" || w.State == "removed" {
		a.cancelTimers()
		a.cycleSinceUS = nil
		a.startObservations = startObservations{}
		a.joinedAt = time.Time{}
		a.recoveryDelay = 0
		return nil
	}
	if a.joined || w.LaunchNonce == nil {
		a.joinAlarm.clear()
	}
	if w.State != "recovering" {
		a.recoveryAlarm.clear()
		a.warningAlarm.clear()
		if w.State == "running" && a.cycleSinceUS != nil && a.joined && !a.joinedAt.IsZero() && a.lostLinkNonce == "" {
			threshold := a.options.RecoveryWarning()
			if threshold <= 0 {
				return errors.New("invalid recovery warning threshold")
			}
			a.alarm(&a.warningAlarm, a.joinedAt.Add(threshold))
		} else if w.State == "running" && a.cycleSinceUS == nil {
			a.recoveryDelay = 0
		}
		return nil
	}
	if w.RecoveringSinceUS == nil {
		return errors.New("recovering worker has no start time")
	}
	if a.cycleSinceUS == nil {
		since := *w.RecoveringSinceUS
		a.cycleSinceUS = &since
	}
	since := time.UnixMicro(*w.RecoveringSinceUS)
	threshold := a.options.RecoveryWarning()
	if threshold <= 0 {
		return errors.New("invalid recovery warning threshold")
	}
	warning := recoveryWarning(w.State, a.options.AppName, since, a.options.Now(), threshold)
	warning = a.warnAppUpdate(ctx, w, warning)
	if warning != value(w.Reason) {
		w = cloneWorker(w)
		w.Reason = nil
		if warning != "" {
			w.Reason = &warning
		}
		if err := a.write(ctx, w, a.operation); err != nil {
			return err
		}
	}
	if warning == "" {
		a.alarm(&a.warningAlarm, since.Add(threshold).Add(time.Nanosecond))
	} else {
		a.warningAlarm.clear()
	}
	if (a.operation == nil || a.resumeAfterJoin) && w.LaunchNonce == nil {
		if a.recoveryAlarm.fire == nil {
			a.recoveryDelay = nextRecoveryDelay(a.recoveryDelay)
			a.alarm(&a.recoveryAlarm, a.options.Now().Add(a.recoveryDelay))
		}
	} else {
		a.recoveryAlarm.clear()
	}
	return nil
}

func (a *Actor) captureAppProcess(pid int) {
	if pid > 0 {
		if identity, err := localruntime.IdentifyProcess(pid); err == nil {
			a.appProcess = &identity
		}
	}
}
