package codex

import (
	"context"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"time"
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
