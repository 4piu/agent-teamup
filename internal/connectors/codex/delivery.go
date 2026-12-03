package codex

import (
	"context"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

type nativeActivity = localroom.AgentStatus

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
	room.rollout.publishLimit = func(observed localroom.LimitObservation) {
		observed.Subject = room.subject
		room.ObserveLimitDelivery(runtimeCtx, observed)
	}
	status, display, publish := room.rollout.publishable(time.Now())
	room.nativeActivity = status
	// A recorded failure ends the turn even when the displayed status is unknown.
	endedWithFailure := status.Reason != nil && status.Reason.Code == "unknown_failure" && status.ObservedAt != nil
	idle := room.rollout.busyRoot() == nil && (status.Status == "idle" || endedWithFailure)
	if room.nativeIdle.Swap(idle) != idle {
		room.DeliveryChanged()
	}
	if !publish {
		return
	}
	publishCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), localRequestTimeout)
	_ = room.UpdateStatus(publishCtx, display)
	cancel()
}

// sessionEvent records a hook observation in memory and wakes the observer
// loop, which publishes it after the hook has been answered (CW-10).
func (room *localRoom) sessionEvent(turnID, event string, at time.Time) {
	if room.rollout == nil {
		return
	}
	room.rollout.hookEvent(turnID, event, at)
	select {
	case room.wake <- struct{}{}:
	default:
	}
}

type nativeQueueOutcome struct {
	state, code, summary, submissionID, activeTurnID, nativeTurnID, nativeThreadID string
}
