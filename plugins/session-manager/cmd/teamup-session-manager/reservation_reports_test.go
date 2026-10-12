package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/store"
)

func TestDurableReportsKeepPreJournalUncertaintySeparate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	state, err := store.Open(ctx, filepath.Join(dir, "state.sqlite3"), "prj_0123456789abcdefghjkmnpqrs")
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	for _, command := range []string{"cmd_failed_reservation", "cmd_unresolved_reservation"} {
		var attempt store.ReservationAttempt
		_, _, err := state.ReserveBinding(ctx, store.BindingReservationRequest{CommandID: command, InputDigest: strings.Repeat("a", 64), Operation: "worker.spawn", ProfileID: "default", AdapterID: "codex-app-server", SubjectNamespace: "codex"})
		if err != nil {
			t.Fatal(err)
		}
		if command == "cmd_unresolved_reservation" {
			if err := state.RegisterReservation(ctx, command, "", 0); err != nil {
				t.Fatal(err)
			}
			if attempt, err = state.AttemptReservation(ctx, command); err != nil {
				t.Fatal(err)
			}
		}
		if err := state.FinishReservation(ctx, command, attempt, "interrupted", "fixture", nil); err != nil {
			t.Fatal(err)
		}
	}
	reports := durableReports{state: state}
	ordinary, err := reports.ListPendingReports(ctx, 100)
	if err != nil || len(ordinary) != 0 {
		t.Fatalf("reservation entered ordinary late proof: %+v err=%v", ordinary, err)
	}
	pending, err := reports.ListPendingReservationReports(ctx, 100)
	if err != nil || len(pending) != 2 {
		t.Fatalf("reservation reports=%+v err=%v", pending, err)
	}
	for _, report := range pending {
		want := "failed"
		if report.CommandID == "cmd_unresolved_reservation" {
			want = "outcome_unknown"
		}
		if report.Outcome.Terminal != want || report.Outcome.Code != "interrupted" || report.Outcome.Summary != "fixture" {
			t.Fatalf("wrong report: %+v", report)
		}
		if err := reports.MarkReportSettled(ctx, store.OrdinaryReportKey(report.CommandID), "applied"); err != nil {
			t.Fatal(err)
		}
		reservation, found, err := state.BindingReservation(ctx, report.CommandID)
		if err != nil || !found || !reservation.ReportPending {
			t.Fatalf("journal settlement swallowed reservation report: %+v err=%v", reservation, err)
		}
		// The reservation settles only with its own tuple's receipt.
		report.Key, report.Kind = store.OrdinaryReportKey(report.CommandID), "ordinary"
		if _, err := reports.RecordReport(ctx, report); err != nil {
			t.Fatal(err)
		}
		if err := reports.MarkReportSettled(ctx, store.OrdinaryReportKey(report.CommandID), "applied"); err != nil {
			t.Fatal(err)
		}
		reservation, found, err = state.BindingReservation(ctx, report.CommandID)
		if err != nil || !found || reservation.ReportPending || reservation.State == "consumed" {
			t.Fatalf("report changed attempt ownership: %+v err=%v", reservation, err)
		}
	}
	pending, err = reports.ListPendingReservationReports(ctx, 100)
	if err != nil || len(pending) != 0 {
		t.Fatalf("settled reports remain: %+v err=%v", pending, err)
	}
}
