// Package service runs the session manager's public R6 service-command loop.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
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
	// RecordReport persists a report with no journal tuple before its first
	// send and returns the stored tuple (the first one stored wins).
	RecordReport(context.Context, PendingReport) (PendingReport, error)
	MarkReportSettled(context.Context, string, string) error
}

// ReservationReportStore is deliberately separate from ordinary journal
// reports: an uncertain launch is not a proved refinement, whereas a definite
// failed reservation can refine the core's uncertain command outcome.
type ReservationReportStore interface {
	ListPendingReservationReports(context.Context, int) ([]PendingReport, error)
	// MarkReservationReportSettled settles the reservation and acknowledges
	// its report tuple with the core's application.
	MarkReservationReportSettled(context.Context, string, string, string) error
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
	// ReportRetryInitial and ReportRetryMax pace retries of pre-journal
	// reports left pending by a transient failure; zero means 5s and 10m.
	ReportRetryInitial time.Duration
	ReportRetryMax     time.Duration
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
	reservations, _ := reports.(ReservationReportStore)
	var reservationRetry <-chan time.Time
	reservationAttempts := 0
	retryReservations := func() error {
		if reservations == nil {
			return nil
		}
		deferred, err := recoverPendingReservationReports(runCtx, client, reservations, reports)
		if err != nil {
			return err
		}
		reservationRetry = nil
		if deferred {
			reservationRetry = time.After(reportRetryDelay(reservationAttempts, options))
			reservationAttempts++
		} else {
			reservationAttempts = 0
		}
		return nil
	}
	if err := retryReservations(); err != nil {
		return err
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
		case <-reservationRetry:
			if err := retryReservations(); err != nil {
				return err
			}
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

// recoverPendingReports sends every unacknowledged tuple once at startup. A
// transient reporting failure leaves the tuple pending for the reconciler's
// retry; only a lost or fenced service session stops the service.
func recoverPendingReports(ctx context.Context, client Client, reports ReportStore) error {
	pending, err := reports.ListPendingReports(ctx, 1000)
	if err != nil {
		return fmt.Errorf("read pending service-command reports: %w", err)
	}
	for _, item := range pending {
		if item.CommandID == "" || item.Key == "" {
			return errors.New("pending service-command report has no command ID or key")
		}
		if err := reportAndSettle(ctx, client, reports, item); err != nil && sessionLost(err) {
			return fmt.Errorf("recover pending service-command report: %w", err)
		}
	}
	return nil
}

// transientReport reports a reporting failure that can succeed later
// unchanged: a transport failure, a server error or rate limiting. A
// conflict with the core's outcome is not transient.
func transientReport(err error) bool {
	var transport *url.Error
	var network net.Error
	if errors.As(err, &transport) || errors.As(err, &network) {
		return true
	}
	var failure *teamup.ResponseError
	return errors.As(err, &failure) && (failure.Status >= 500 || failure.Status == http.StatusTooManyRequests)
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

// recoverPendingReservationReports sends pending pre-journal reports. It
// reports deferred when a transient failure left some pending: the caller
// retries them with backoff.
func recoverPendingReservationReports(ctx context.Context, client Client, reports ReservationReportStore, tuples ReportStore) (bool, error) {
	for {
		pending, err := reports.ListPendingReservationReports(ctx, 1000)
		if err != nil {
			return false, fmt.Errorf("read pre-journal reports: %w", err)
		}
		if len(pending) == 0 {
			return false, nil
		}
		deferred := false
		for _, item := range pending {
			if item.CommandID == "" || (item.Outcome.Terminal != "failed" && item.Outcome.Terminal != "outcome_unknown") || item.Outcome.Result != nil || item.Outcome.Code == "" || item.Outcome.Summary == "" {
				return false, errors.New("invalid pre-journal terminal report")
			}
			// The tuple stored before any earlier send is the one replayed.
			item.Key, item.Kind = teamupOrdinaryKey(item.CommandID), "ordinary"
			tuple, err := tuples.RecordReport(ctx, item)
			if err != nil {
				return false, fmt.Errorf("record pre-journal report: %w", err)
			}
			application, err := reportReservation(ctx, client, tuple)
			if err != nil {
				if transientReport(err) {
					// The reservation and its tuple stay pending for a retry.
					deferred = true
					continue
				}
				return false, err
			}
			if err := reports.MarkReservationReportSettled(ctx, item.CommandID, tuple.Key, application); err != nil {
				return false, fmt.Errorf("settle pre-journal report: %w", err)
			}
		}
		if deferred {
			return true, nil
		}
	}
}

type commandInspector interface {
	InspectCommand(context.Context, string) (teamup.Command, error)
}

// reportReservation sends a pre-journal tuple and returns the core's
// application; a core that already holds the command's uncertainty needs no
// send, and that is recorded as a duplicate.
func reportReservation(ctx context.Context, client Client, item PendingReport) (string, error) {
	if item.Outcome.Terminal != "outcome_unknown" {
		return report(ctx, client, item)
	}
	inspector, ok := client.(commandInspector)
	if !ok {
		return "", errors.New("pre-journal uncertainty requires exact command observation")
	}
	current, err := inspector.InspectCommand(ctx, item.CommandID)
	if err != nil {
		return "", err
	}
	if current.ID != item.CommandID {
		return "", errors.New("pre-journal report observed a different command")
	}
	if current.State == "outcome_unknown" {
		return "duplicate", nil
	}
	if current.State != "dispatched" {
		return "", errors.New("pre-journal uncertainty conflicts with the core command outcome")
	}
	application, err := report(ctx, client, item)
	// The dispatch session may have been lost between observation and report.
	// Only a fresh observation of the same command's uncertainty covers that
	// exact conflict. Other terminal results and transport errors stay visible.
	var conflict *teamup.ResponseError
	if errors.As(err, &conflict) && conflict.Status == http.StatusConflict && conflict.Code == "resource_conflict" {
		observed, observeErr := inspector.InspectCommand(ctx, item.CommandID)
		if observeErr == nil && observed.ID == item.CommandID && observed.State == "outcome_unknown" {
			return "duplicate", nil
		}
		return "", errors.Join(err, observeErr)
	}
	return application, err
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

// reportRetryDelay doubles the initial delay per attempt, saturating at the
// maximum.
func reportRetryDelay(attempts int, options Options) time.Duration {
	initial, maximum := options.ReportRetryInitial, options.ReportRetryMax
	if initial <= 0 {
		initial = 5 * time.Second
	}
	if maximum < initial {
		maximum = 10 * time.Minute
		if maximum < initial {
			maximum = initial
		}
	}
	delay := initial
	for i := 0; i < attempts && delay < maximum; i++ {
		if delay > maximum/2 {
			return maximum
		}
		delay *= 2
	}
	return min(delay, maximum)
}
