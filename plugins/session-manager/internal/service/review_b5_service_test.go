package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/teamup"
)

type reviewB5WireClient struct {
	*fakeClient
	bodies map[string]string
}

func (c *reviewB5WireClient) ReportResult(_ context.Context, _ string, r teamup.Report) (string, error) {
	b, _ := json.Marshal(r)
	if old, ok := c.bodies[r.Key]; ok && old != string(b) {
		return "", errors.New("idempotency_conflict: same key with changed authority/body")
	}
	c.bodies[r.Key] = string(b)
	return "applied", nil
}

func TestReviewB5PreJournalReportReplayKeepsAuthority(t *testing.T) {
	ctx := context.Background()
	c := &reviewB5WireClient{fakeClient: &fakeClient{}, bodies: map[string]string{}}
	const cmd = "cmd_review_b5_prejournal"
	outcome := Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "launch outcome is not proved"}
	command := teamup.Command{ID: cmd, EffectAuthority: &teamup.EffectAuthority{CommandID: cmd, Epoch: 3}}
	if err := reportCompleted(ctx, c, c.fakeClient, command, outcome); err != nil {
		t.Fatal(err)
	}
	// Production durableReports.ListPendingReservationReports constructs the
	// reservation's outcome (adapted to the fix: the retry goes through the
	// reservation path, which replays the tuple stored before the first send).
	reservations := &b5Reservations{items: []PendingReport{{CommandID: cmd, Outcome: outcome}}}
	if _, err := recoverPendingReservationReports(ctx, c, reservations, c.fakeClient); err != nil {
		t.Fatalf("pre-journal retry changed the frozen live report tuple: %v", err)
	}
	if len(reservations.settled) != 1 {
		t.Fatalf("reservation not settled: %+v", reservations.settled)
	}
}

type b5Reservations struct {
	items   []PendingReport
	settled []string
}

func (r *b5Reservations) ListPendingReservationReports(context.Context, int) ([]PendingReport, error) {
	items := r.items
	r.items = nil
	return items, nil
}

func (r *b5Reservations) MarkReservationReportSettled(_ context.Context, commandID, _, _ string) error {
	r.settled = append(r.settled, commandID)
	return nil
}

func TestReviewB5TransientPendingReportDoesNotKillService(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &fakeClient{reportErr: errors.New("transient core report outage"), pending: []PendingReport{ordinaryPending("cmd_review_b5_pending", Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "lost"})}}
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, c, handlerFunc(func(context.Context, teamup.Command) Outcome {
			return Outcome{Terminal: "failed", Code: "unused", Summary: "unused"}
		}), c, Options{HeartbeatInterval: 100 * time.Millisecond, ClaimInterval: 10 * time.Millisecond})
	}()
	select {
	case err := <-done:
		t.Fatalf("transient pending report killed the service instead of leaving durable retry work: %v", err)
	case <-time.After(100 * time.Millisecond):
		cancel()
		<-done
	}
}
