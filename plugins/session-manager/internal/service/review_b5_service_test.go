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
	// The reservation's startup recording reconstructs only CommandID and
	// Outcome; the tuple stored before the live send (with epoch 3) wins.
	reservations := &b5Reservations{items: []PendingReport{{CommandID: cmd, Outcome: outcome}}, tuples: c.fakeClient}
	if err := recordPendingReservationReports(ctx, reservations, c.fakeClient); err != nil {
		t.Fatal(err)
	}
	if stored := c.fakeClient.recorded[cmd]; stored.EffectEpoch != 3 || stored.Key != "rpt_rcn_"+cmd || stored.Kind != "reconciliation" {
		t.Fatalf("pre-journal tuple lost its captured authority or kind: %+v", stored)
	}
}

// An uncertain pre-journal launch found at startup is recorded as a
// reconciliation from the start; a definite failure is still an ordinary report.
func TestPreJournalUncertaintyIsRecordedAsAReconciliationAtStartup(t *testing.T) {
	ctx := context.Background()
	c := &fakeClient{}
	reservations := &b5Reservations{items: []PendingReport{
		{CommandID: "cmd_startup_unknown", EffectEpoch: 2, Outcome: Outcome{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "launch outcome is not proved"}},
		{CommandID: "cmd_startup_failed", EffectEpoch: 2, Outcome: Outcome{Terminal: "failed", Code: "interrupted", Summary: "no effect"}},
	}, tuples: c}
	if err := recordPendingReservationReports(ctx, reservations, c); err != nil {
		t.Fatal(err)
	}
	unknown, failed := c.recorded["cmd_startup_unknown"], c.recorded["cmd_startup_failed"]
	if unknown.Kind != "reconciliation" || unknown.Key != "rpt_rcn_cmd_startup_unknown" || unknown.EffectEpoch != 2 ||
		failed.Kind != "ordinary" || failed.Key != "rpt_ord_cmd_startup_failed" {
		t.Fatalf("unknown=%+v failed=%+v", unknown, failed)
	}
}

// b5Reservations lists, like the store, only reservations without a tuple.
type b5Reservations struct {
	items  []PendingReport
	tuples *fakeClient
}

func (r *b5Reservations) ListPendingReservationReports(context.Context, int) ([]PendingReport, error) {
	var untupled []PendingReport
	for _, item := range r.items {
		if _, recorded := r.tuples.recorded[item.CommandID]; !recorded {
			untupled = append(untupled, item)
		}
	}
	return untupled, nil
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
