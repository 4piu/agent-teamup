package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/4piu/agent-teamup/internal/localruntime"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

// HostRoom is implemented by the existing passive Teamup client. Reporting
// runs in the owning actor, never in a second writer or retry goroutine.
type HostRoom interface {
	PutWorkerReport(context.Context, string, json.RawMessage) error
	PostCommandResult(context.Context, string, teamup.WorkerCommandResult) error
}

func (a *Actor) workerReport() teamup.WorkerReport {
	w := a.worker
	r := teamup.WorkerReport{Adapter: w.Adapter, State: w.State, SubState: w.SubState, Reason: w.Reason, ReasonDetail: w.reasonDetail, Model: w.Model, Effort: w.Effort, Context: a.observedContext, Limits: append([]teamup.RuntimeLimitWindow{}, a.limits...)}
	if identity := a.appProcess; identity != nil {
		if current, err := localruntime.IdentifyProcess(identity.PID); err == nil && current == *identity {
			r.AppProcess = identity
		}
	}
	if w.State == "running" {
		r.BackgroundTasks = a.backgroundTasks
	}
	if w.LaunchNonce != nil {
		r.Autocompact = "auto"
		if w.LaunchAutocompact != nil {
			r.Autocompact = *w.LaunchAutocompact
		}
	}
	for i := range r.Limits {
		r.Limits[i].Historical = a.options.Now().Sub(r.Limits[i].ObservedAt) > 15*time.Minute
	}
	if w.ResumesAtUS != nil {
		t := time.UnixMicro(*w.ResumesAtUS).UTC().Format(time.RFC3339Nano)
		r.ResumesAt = &t
	}
	if w.RecoveringSinceUS != nil {
		s := time.UnixMicro(*w.RecoveringSinceUS).UTC().Format(time.RFC3339Nano)
		r.RecoveringSince = &s
	}
	return r
}

// report sends the current observation once. State changes invoke it directly;
// connect invokes it for every actor; heartbeat retries a failed send only.
func (a *Actor) report(ctx context.Context) {
	// A running report is Create/Adopt's room commit. Only the operation may
	// send it until committed, including on reconnect and context updates.
	if op := a.operation; op != nil && (op.Kind == "create" || op.Kind == "add_existing") && op.Commit.State != "committed" && a.worker.State == "running" {
		return
	}
	if a.worker.State == "removed" || a.reportRemoved {
		a.reportPending = false
		return
	}
	a.contextReportedAt = a.options.Now()
	a.contextDirty = false
	a.contextAlarm.clear()
	body, err := json.Marshal(a.workerReport())
	if err == nil {
		err = a.room.PutWorkerReport(ctx, a.worker.MemberID, body)
	}
	a.reportPending = err != nil
	var refusal *teamup.ResponseError
	if errors.As(err, &refusal) && refusal.Status >= 400 && refusal.Status < 500 {
		a.reportPending = false
		if refusal.Status == 409 && refusal.Code == "member_removed" {
			a.reportRemoved = true
		} else if a.options.Log != nil {
			a.options.Log(fmt.Sprintf("Worker report refused: %s %s.", refusal.Code, refusal.Message))
		}
	}
}
func (a *Actor) reportOutcome(ctx context.Context, o outcomeRecord) {
	_ = reportStoredOutcome(ctx, a.store, a.room, o, a.options.Now)
}
func (a *Actor) reportOutcomes(ctx context.Context) error {
	outcomes, err := a.store.loadOutcomes(ctx, a.worker.MemberID)
	if err != nil {
		return err
	}
	for _, o := range outcomes {
		if o.AckedAtUS == nil {
			a.reportOutcome(ctx, o)
		}
	}
	return nil
}

func reportStoredOutcome(ctx context.Context, store *HostStore, room HostRoom, o outcomeRecord, now func() time.Time) error {
	result := teamup.WorkerCommandResult{Outcome: o.Outcome, Text: o.Text, Result: append(json.RawMessage(nil), o.Result...)}
	if err := room.PostCommandResult(ctx, o.CommandID, result); err != nil {
		return err
	}
	// A lost answer or failed ACK write retains the exact result for replay.
	// Bare 409 errors never delete or acknowledge a durable result.
	return store.acknowledgeOutcome(ctx, o, now().UTC().UnixMicro())
}
