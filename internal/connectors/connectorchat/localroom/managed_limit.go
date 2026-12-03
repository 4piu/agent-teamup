package localroom

import (
	"context"
	"time"
)

func (a *deliveryActor) managedLimitGate(ctx context.Context, now time.Time, paused bool) bool {
	reporter, managed := a.port.(interface{ ReportMailWaiting(context.Context) error })
	if !managed {
		return false
	}
	worker := a.room.OwnMember().Worker
	if worker == nil || worker.State != "limited" {
		a.managedMailReported = false
		return false
	}
	a.hold("app reached its usage limit")
	if paused || a.managedMailReported {
		return true
	}
	due, err := deliveryDue(a.summary, a.room.deliverySettings(), now)
	if err != nil {
		a.fail(err)
		return true
	}
	if a.record.Batch == nil && (due.IsZero() || now.Before(due)) {
		a.nextDue = due
		return true
	}
	if a.record.Batch == nil && a.summary.Count <= int64(len(a.record.ReadAhead)) && a.summary.Count <= int64(a.settings().MessageCount) {
		window, generation, err := a.room.newestDeliveryMessages(ctx, a.record.DeliveredThrough, a.summary.ThroughSequence, a.settings().MessageCount)
		if err != nil {
			a.failHold(err)
			return true
		}
		if generation != a.generation || !a.room.IsCurrentSession(generation) || allDeliveryRead(window, a.summary.Count, a.record.ReadAhead) {
			return true
		}
	}
	if err := reporter.ReportMailWaiting(ctx); err != nil {
		a.fail(err)
		return true
	}
	a.managedMailReported = true
	return true
}
