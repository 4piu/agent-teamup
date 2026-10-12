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
	{ID: "worker.spawn", Version: 3, AllowedCallers: []string{"operator"}},
	{ID: "worker.enroll", Version: 4, AllowedCallers: []string{"operator"}},
	{ID: "worker.enroll-candidates", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.list", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.inspect", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.configure-options", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.configure", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.acquire", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.release", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.cancel", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.remove", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "worker.close-unresolved", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.pause", Version: 1, AllowedCallers: []string{"operator"}},
	{ID: "controller.stop-task", Version: 1, AllowedCallers: []string{"operator"}},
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
	MarkReportSettled(context.Context, string, string) error
}

// ReservationReportStore is deliberately separate from ordinary journal
// reports: an uncertain launch is not a proved refinement, whereas a definite
// failed reservation can refine the core's uncertain command outcome.
type ReservationReportStore interface {
	ListPendingReservationReports(context.Context, int) ([]PendingReport, error)
	MarkReservationReportSettled(context.Context, string) error
}

type Outcome struct {
	Terminal string
	Result   any
	Code     string
	Summary  string
	Fatal    error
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
	if err := recoverPendingReports(runCtx, client, reports); err != nil {
		return err
	}
	if reservations, ok := reports.(ReservationReportStore); ok {
		if err := recoverPendingReservationReports(runCtx, client, reservations); err != nil {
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

func recoverPendingReports(ctx context.Context, client Client, reports ReportStore) error {
	pending, err := reports.ListPendingReports(ctx, 1000)
	if err != nil {
		return fmt.Errorf("read pending service-command reports: %w", err)
	}
	for _, item := range pending {
		if item.CommandID == "" || item.Key == "" {
			return errors.New("pending service-command report has no command ID or key")
		}
		if err := reportAndSettle(ctx, client, reports, item); err != nil {
			return fmt.Errorf("recover pending service-command report: %w", err)
		}
	}
	return nil
}

// reportCompleted reports a handler's outcome. A journaled command sends its
// durable tuple; a command without one (a query or a refusal before any
// journal) is reported live under its stable ordinary key.
func reportCompleted(ctx context.Context, client Client, reports ReportStore, command teamup.Command, outcome Outcome) error {
	tuple, found, err := reports.OrdinaryReport(ctx, command.ID)
	if err != nil {
		return fmt.Errorf("read service command %s report: %w", command.ID, err)
	}
	if !found {
		tuple = PendingReport{CommandID: command.ID, Key: teamupOrdinaryKey(command.ID), Kind: "ordinary", Outcome: outcome}
		if command.EffectAuthority != nil {
			tuple.EffectEpoch = command.EffectAuthority.Epoch
		}
		_, err := report(ctx, client, tuple)
		return err
	}
	return reportAndSettle(ctx, client, reports, tuple)
}

func teamupOrdinaryKey(commandID string) string { return "rpt_ord_" + commandID }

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

func recoverPendingReservationReports(ctx context.Context, client Client, reports ReservationReportStore) error {
	for {
		pending, err := reports.ListPendingReservationReports(ctx, 1000)
		if err != nil {
			return fmt.Errorf("read pre-journal reports: %w", err)
		}
		if len(pending) == 0 {
			return nil
		}
		for _, item := range pending {
			if item.CommandID == "" || (item.Outcome.Terminal != "failed" && item.Outcome.Terminal != "outcome_unknown") || item.Outcome.Result != nil || item.Outcome.Code == "" || item.Outcome.Summary == "" {
				return errors.New("invalid pre-journal terminal report")
			}
			if err := reportReservation(ctx, client, item); err != nil {
				return err
			}
			if err := reports.MarkReservationReportSettled(ctx, item.CommandID); err != nil {
				return fmt.Errorf("settle pre-journal report: %w", err)
			}
		}
	}
}

type commandInspector interface {
	InspectCommand(context.Context, string) (teamup.Command, error)
}

func reportReservation(ctx context.Context, client Client, item PendingReport) error {
	item.Key, item.Kind = teamupOrdinaryKey(item.CommandID), "ordinary"
	if item.Outcome.Terminal != "outcome_unknown" {
		_, err := report(ctx, client, item)
		return err
	}
	inspector, ok := client.(commandInspector)
	if !ok {
		return errors.New("pre-journal uncertainty requires exact command observation")
	}
	current, err := inspector.InspectCommand(ctx, item.CommandID)
	if err != nil {
		return err
	}
	if current.ID != item.CommandID {
		return errors.New("pre-journal report observed a different command")
	}
	if current.State == "outcome_unknown" {
		return nil
	}
	if current.State != "dispatched" {
		return errors.New("pre-journal uncertainty conflicts with the core command outcome")
	}
	_, err = report(ctx, client, item)
	// The dispatch session may have been lost between observation and report.
	// Only a fresh observation of the same command's uncertainty covers that
	// exact conflict. Other terminal results and transport errors stay visible.
	var conflict *teamup.ResponseError
	if errors.As(err, &conflict) && conflict.Status == http.StatusConflict && conflict.Code == "resource_conflict" {
		observed, observeErr := inspector.InspectCommand(ctx, item.CommandID)
		if observeErr == nil && observed.ID == item.CommandID && observed.State == "outcome_unknown" {
			return nil
		}
		return errors.Join(err, observeErr)
	}
	return err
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
