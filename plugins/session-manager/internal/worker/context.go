package worker

import (
	"context"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
	"time"
)

// observeContext runs only in the owning actor. A trailing timer publishes
// the newest sample even if no further native event arrives.
func (a *Actor) observeContext(ctx context.Context, usage *teamup.WorkerContext) {
	a.observedContext = usage
	a.contextDirty = true
	due := a.contextReportedAt.Add(time.Second)
	if a.contextReportedAt.IsZero() || !a.options.Now().Before(due) {
		a.report(ctx)
		return
	}
	a.alarm(&a.contextAlarm, due)
}

func (a *Actor) resetContext() {
	if a.observedContext != nil {
		a.contextDirty = true
	}
	a.observedContext = nil
	a.contextAlarm.clear()
}
