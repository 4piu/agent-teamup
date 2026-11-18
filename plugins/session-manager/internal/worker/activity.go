package worker

import (
	"context"
	"time"
)

type activityRoom interface {
	PutWorkerActivity(context.Context, string, *string) error
}

// Activity is an observation held only by the actor. Failed sends are dropped;
// the timer represents a new coalesced value, never a retry of a failed send.
func (a *Actor) observeActivity(ctx context.Context, text *string) {
	if (text == nil && a.activity == nil) || (text != nil && a.activity != nil && *text == *a.activity) {
		return
	}
	if text != nil {
		v := *text
		a.activity = &v
	} else {
		a.activity = nil
	}
	if text == nil {
		a.sendActivity(ctx)
		return
	}
	due := a.activitySentAt.Add(time.Second)
	if a.activitySentAt.IsZero() || !a.options.Now().Before(due) {
		a.sendActivity(ctx)
	} else {
		a.alarm(&a.activityAlarm, due)
	}
}
func (a *Actor) sendActivity(ctx context.Context) {
	a.activityAlarm.clear()
	if a.worker.State == "removed" || a.reportRemoved {
		return
	}
	if room, ok := a.room.(activityRoom); ok {
		_ = room.PutWorkerActivity(ctx, a.worker.MemberID, a.activity)
	}
	if a.activity != nil {
		a.activitySentAt = a.options.Now()
	}
}
