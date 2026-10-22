// Package service runs the session manager's public R6 service-command loop.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

var publishedOperations = []teamup.PublishedOperation{
	{ID: "worker.spawn-options", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.spawn", Version: 3, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.enroll", Version: 4, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.clear", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.compact", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.enroll-candidates", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.list", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.processes", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.inspect", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.configure-options", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.configure", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.acquire", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.release", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.cancel", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.remove", Version: 2, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.close-unresolved", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.pause", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.stop-task", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.turns", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.conversation", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.conversation-item", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.message", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.message-cancel", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.message-discard", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.message-resend", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
	{ID: "worker.message-steer", Version: 1, AllowedCallers: []string{"operator", "coordinator"}},
}

type Client interface {
	Publish(context.Context, bool, []teamup.PublishedOperation) error
	Claim(context.Context) (*teamup.Command, error)
	ReportResult(context.Context, string, teamup.Report) (string, error)
}

type Handler interface {
	Handle(context.Context, teamup.Command) Outcome
}

// PendingReport is one durable report tuple (or a pre-journal reservation
// report): its stable key, kind, captured effect epoch and immutable body.
type PendingReport struct {
	CommandID   string
	Key, Kind   string
	EffectEpoch int64
	Outcome     Outcome
	Evidence    json.RawMessage
}

// ReportStore holds the manager's durable report tuples. A journaled
// command's terminal wrote its ordinary tuple; the loop sends that tuple,
// never a re-derived outcome.
type ReportStore interface {
	ListPendingReports(context.Context, int) ([]PendingReport, error)
	OrdinaryReport(context.Context, string) (PendingReport, bool, error)
	// RecordReport persists a report with no journal tuple before its first
	// send and returns the stored tuple (the first one stored wins).
	RecordReport(context.Context, PendingReport) (PendingReport, error)
	MarkReportSettled(context.Context, string, string) error
}

// ReservationReportStore lists pre-journal outcomes still owed to the core.
// Their tuples are sent by the reconciler, which applies the pre-journal
// rule (an uncertain launch never refines a finished command) and settles
// the reservation only with the tuple's own receipt.
type ReservationReportStore interface {
	ListPendingReservationReports(context.Context, int) ([]PendingReport, error)
}

type Outcome struct {
	Terminal string
	Result   any
	Code     string
	Summary  string
	Fatal    error
	// CoreCompletes marks a command the core finishes through its own
	// finalizer, so no ordinary report is sent for it: an ordinary report would
	// complete the command first and make the finalizer's own write a
	// contradiction.
	CoreCompletes bool
}

type Options struct {
	HeartbeatInterval time.Duration
	ClaimInterval     time.Duration
	// OnStopping cancels associated background work before handlers are joined.
	OnStopping func()
}

func Run(ctx context.Context, client Client, handler Handler, reports ReportStore, options Options) error {
	if client == nil || handler == nil || reports == nil {
		return errors.New("service client, handler, and report store are required")
	}
	if options.HeartbeatInterval < 100*time.Millisecond || options.HeartbeatInterval > 5*time.Minute {
		return errors.New("heartbeat interval is outside the supported bound")
	}
	if options.ClaimInterval == 0 {
		options.ClaimInterval = 50 * time.Millisecond
	}
	if options.ClaimInterval < 10*time.Millisecond || options.ClaimInterval > time.Second {
		return errors.New("claim interval is outside the supported bound")
	}
	if err := client.Publish(ctx, true, catalog()); err != nil {
		return fmt.Errorf("publish initial service health: %w", err)
	}
	runCtx, cancel := context.WithCancelCause(ctx)
	var stopping sync.Once
	stop := func(cause error) {
		cancel(cause)
		stopping.Do(func() {
			if options.OnStopping != nil {
				options.OnStopping()
			}
		})
	}
	var work sync.WaitGroup
	defer func() { stop(nil); work.Wait() }()
	work.Add(1)
	go func() {
		defer work.Done()
		heartbeat(runCtx, client, options.HeartbeatInterval, stop)
	}()
	// Pending tuples are sent and retried by the manager's reconciler on
	// its durable schedule; startup only makes sure every pending
	// pre-journal outcome has its tuple.
	if reservations, ok := reports.(ReservationReportStore); ok {
		if err := recordPendingReservationReports(runCtx, reservations, reports); err != nil {
			return err
		}
	}
	type completed struct {
		command teamup.Command
		outcome Outcome
	}
	results := make(chan completed)
	claimTicker := time.NewTicker(options.ClaimInterval)
	defer claimTicker.Stop()
	for {
		select {
		case <-runCtx.Done():
			if ctx.Err() != nil {
				return nil
			}
			return context.Cause(runCtx)
		case <-claimTicker.C:
			command, err := client.Claim(runCtx)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if runCtx.Err() != nil {
					return context.Cause(runCtx)
				}
				return fmt.Errorf("claim service command: %w", err)
			}
			if command == nil {
				continue
			}
			// Claim remains the exclusive durable dispatch boundary. Native
			// reservation and exact replay belong to the handler; an unrelated
			// slow worker must not stall subsequent queries or controls.
			work.Add(1)
			go func(command teamup.Command) {
				defer work.Done()
				if runCtx.Err() != nil {
					return
				}
				outcome := handler.Handle(runCtx, command)
				if outcome.Fatal != nil {
					stop(fmt.Errorf("service command %s aborted without a terminal report: %w", command.ID, outcome.Fatal))
					return
				}
				select {
				case results <- completed{command, outcome}:
				case <-runCtx.Done():
				}
			}(*command)
		case result := <-results:
			if runCtx.Err() != nil {
				continue
			}
			if result.outcome.CoreCompletes {
				continue
			}
			if err := reportCompleted(runCtx, client, reports, result.command, result.outcome); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if runCtx.Err() != nil {
					return context.Cause(runCtx)
				}
				return err
			}
		}
	}
}

// sessionLost reports a failure that ends this service session (the core
// refused its authentication or fenced it); any other reporting failure is
// transient and leaves the durable tuple pending.
func sessionLost(err error) bool {
	var failure *teamup.ResponseError
	return errors.As(err, &failure) && (failure.Status == http.StatusUnauthorized || failure.Status == http.StatusForbidden)
}

// reportCompleted reports a handler's outcome from its durable tuple. A
// command whose terminal wrote none (no journal) gets one stored before
// the first send, under its stable ordinary key and captured authority.
func reportCompleted(ctx context.Context, client Client, reports ReportStore, command teamup.Command, outcome Outcome) error {
	tuple, found, err := reports.OrdinaryReport(ctx, command.ID)
	if err != nil {
		return fmt.Errorf("read service command %s report: %w", command.ID, err)
	}
	if !found {
		live := PendingReport{CommandID: command.ID, Key: teamupOrdinaryKey(command.ID), Kind: "ordinary", Outcome: outcome}
		if outcome.Terminal == "outcome_unknown" {
			// A journal-less uncertainty is persisted and sent as a
			// reconciliation from the start; no ordinary report goes first.
			live.Key, live.Kind = teamupReconciliationKey(command.ID), "reconciliation"
		}
		if command.EffectAuthority != nil {
			live.EffectEpoch = command.EffectAuthority.Epoch
		}
		if tuple, err = reports.RecordReport(ctx, live); err != nil {
			return fmt.Errorf("record service command %s report: %w", command.ID, err)
		}
	}
	if err := reportAndSettle(ctx, client, reports, tuple); err != nil && sessionLost(err) {
		return err
	}
	return nil
}

func teamupOrdinaryKey(commandID string) string { return "rpt_ord_" + commandID }

func teamupReconciliationKey(commandID string) string { return "rpt_rcn_" + commandID }

func reportAndSettle(ctx context.Context, client Client, reports ReportStore, item PendingReport) error {
	application, err := report(ctx, client, item)
	if err != nil {
		return err
	}
	if err := reports.MarkReportSettled(ctx, item.Key, application); err != nil {
		return fmt.Errorf("mark service command %s report settled: %w", item.CommandID, err)
	}
	return nil
}

// recordPendingReservationReports stores the tuple of every pre-journal
// outcome still owed to the core, with its captured epoch, before any send.
// The listing returns only reservations without a tuple, so it is drained
// page by page independently of any receipt; a page that records nothing
// new is an error rather than a spin.
func recordPendingReservationReports(ctx context.Context, reports ReservationReportStore, tuples ReportStore) error {
	previous := ""
	for {
		pending, err := reports.ListPendingReservationReports(ctx, 1000)
		if err != nil {
			return fmt.Errorf("read pre-journal reports: %w", err)
		}
		if len(pending) == 0 {
			return nil
		}
		if pending[0].CommandID == previous {
			return errors.New("pre-journal report listing did not advance after recording its tuples")
		}
		previous = pending[0].CommandID
		if err := recordReservationPage(ctx, pending, tuples); err != nil {
			return err
		}
	}
}

func recordReservationPage(ctx context.Context, pending []PendingReport, tuples ReportStore) error {
	for _, item := range pending {
		if item.CommandID == "" || (item.Outcome.Terminal != "failed" && item.Outcome.Terminal != "outcome_unknown") || item.Outcome.Result != nil || item.Outcome.Code == "" || item.Outcome.Summary == "" {
			return errors.New("invalid pre-journal terminal report")
		}
		item.Key, item.Kind = teamupOrdinaryKey(item.CommandID), "ordinary"
		if item.Outcome.Terminal == "outcome_unknown" {
			// An uncertain launch is sent as a reconciliation from the start,
			// with the original command's evidence; no ordinary report goes
			// first.
			item.Key, item.Kind = teamupReconciliationKey(item.CommandID), "reconciliation"
		}
		if _, err := tuples.RecordReport(ctx, item); err != nil {
			return fmt.Errorf("record pre-journal report: %w", err)
		}
	}
	return nil
}

func heartbeat(ctx context.Context, client Client, interval time.Duration, cancel context.CancelCauseFunc) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := client.Publish(ctx, true, catalog()); err != nil && ctx.Err() == nil {
				cancel(fmt.Errorf("publish service heartbeat: %w", err))
				return
			}
		}
	}
}

func catalog() []teamup.PublishedOperation {
	result := make([]teamup.PublishedOperation, len(publishedOperations))
	for index, operation := range publishedOperations {
		result[index] = operation
		result[index].AllowedCallers = append([]string(nil), operation.AllowedCallers...)
	}
	return result
}

// report sends one report and returns the core's application of it.
func report(ctx context.Context, client Client, item PendingReport) (string, error) {
	outcome := item.Outcome
	switch outcome.Terminal {
	case "succeeded":
		if outcome.Code != "" || outcome.Summary != "" || outcome.Result == nil {
			return "", errors.New("invalid successful handler outcome")
		}
	case "failed", "outcome_unknown":
		if outcome.Result != nil || outcome.Code == "" || outcome.Summary == "" {
			return "", fmt.Errorf("invalid %s handler outcome", outcome.Terminal)
		}
	default:
		return "", fmt.Errorf("handler returned invalid terminal %q", outcome.Terminal)
	}
	wire := teamup.Report{Key: item.Key, Kind: item.Kind, Outcome: outcome.Terminal, Result: outcome.Result,
		Code: outcome.Code, Summary: outcome.Summary, Evidence: item.Evidence}
	if item.EffectEpoch > 0 {
		wire.EffectAuthority = &teamup.EffectAuthority{CommandID: item.CommandID, Epoch: item.EffectEpoch}
	}
	application, err := client.ReportResult(ctx, item.CommandID, wire)
	if err != nil {
		return "", fmt.Errorf("report service command %s: %w", item.CommandID, err)
	}
	return application, nil
}
