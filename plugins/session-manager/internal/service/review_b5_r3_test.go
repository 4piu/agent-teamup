package service

import (
	"context"
	"fmt"
	"testing"
)

// Codex's G1 repro, adapted to the listing contract: the fake mirrors the
// production LIMIT and lists only reservations without a recorded tuple; no
// item ever gets a receipt here, so draining must not depend on one.
type reviewB5R3LimitedReservations struct {
	items  []PendingReport
	tuples *fakeClient
}

func (r *reviewB5R3LimitedReservations) ListPendingReservationReports(_ context.Context, limit int) ([]PendingReport, error) {
	var untupled []PendingReport
	for _, item := range r.items {
		if _, recorded := r.tuples.recorded[item.CommandID]; !recorded {
			untupled = append(untupled, item)
		}
	}
	return untupled[:min(limit, len(untupled))], nil
}

func TestReviewB5R3StartupRecordsEveryPendingReservation(t *testing.T) {
	tuples := &fakeClient{}
	r := &reviewB5R3LimitedReservations{tuples: tuples}
	for n := 0; n < 1001; n++ {
		r.items = append(r.items, PendingReport{CommandID: fmt.Sprintf("cmd_review_b5_r3_%04d", n), EffectEpoch: 3,
			Outcome: Outcome{Terminal: "failed", Code: "manager_restarted", Summary: "manager restarted before launch"}})
	}
	if err := recordPendingReservationReports(context.Background(), r, tuples); err != nil {
		t.Fatal(err)
	}
	if len(tuples.recorded) != len(r.items) {
		t.Fatalf("startup silently stranded pending reservations: tuples=%d reservations=%d", len(tuples.recorded), len(r.items))
	}
	if stored := tuples.recorded["cmd_review_b5_r3_1000"]; stored.EffectEpoch != 3 {
		t.Fatalf("the second page lost its captured authority: %+v", stored)
	}
}

// A listing that never advances is an error, not a spin.
func TestReviewB5R3StuckListingIsAnError(t *testing.T) {
	stuck := &stuckReservations{item: PendingReport{CommandID: "cmd_stuck", Outcome: Outcome{Terminal: "failed", Code: "x", Summary: "y"}}}
	if err := recordPendingReservationReports(context.Background(), stuck, &fakeClient{}); err == nil {
		t.Fatal("a listing that never advanced was accepted")
	}
}

type stuckReservations struct{ item PendingReport }

func (r *stuckReservations) ListPendingReservationReports(context.Context, int) ([]PendingReport, error) {
	return []PendingReport{r.item}, nil
}
