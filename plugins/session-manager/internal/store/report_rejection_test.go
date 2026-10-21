package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func successBody(size int) ReportBody {
	return ReportBody{Terminal: "succeeded", Result: json.RawMessage(`{"filler":"` + strings.Repeat("x", size) + `"}`)}
}

func reportState(t *testing.T, s *Store, key string) (state string, count int, body ReportBody) {
	t.Helper()
	var encoded string
	if err := s.db.QueryRow(`SELECT state,rejection_count,body_json FROM operation_reports WHERE report_key=?`, key).Scan(&state, &count, &encoded); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(encoded), &body); err != nil {
		t.Fatal(err)
	}
	return state, count, body
}

func dueKeys(t *testing.T, s *Store) []string {
	t.Helper()
	due, err := s.DueReports(context.Background(), time.Now().Add(time.Hour), 100)
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, report := range due {
		keys = append(keys, report.Key)
	}
	return keys
}

// C-5: the first 400 replaces a success report with a small failed one and keeps it pending (and due); a 400 on the
// replacement ends it in rejected_terminal, which due selection never picks again.
func TestRejectReportReplacesOnceThenStops(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	const command = "cmd_0123456789abcdefghjkmnpqrs"
	if _, err := s.RecordReport(ctx, command, 0, "ordinary", successBody(2<<20)); err != nil {
		t.Fatal(err)
	}
	key := OrdinaryReportKey(command)
	outcome, err := s.RejectReport(ctx, key, time.Now())
	if err != nil || outcome != ReportReplaced {
		t.Fatalf("first 400: %v %v", outcome, err)
	}
	state, count, body := reportState(t, s, key)
	if state != "pending" || count != 1 || body.Terminal != "failed" || body.Code != ResultRejectedCode || body.Summary != ResultRejectedSummary || body.Result != nil {
		t.Fatalf("replacement: state=%s count=%d body=%+v", state, count, body)
	}
	var size int
	if err := s.db.QueryRow(`SELECT length(body_json) FROM operation_reports WHERE report_key=?`, key).Scan(&size); err != nil || size > 512 {
		t.Fatalf("the large body is still stored: %d bytes %v", size, err)
	}
	if keys := dueKeys(t, s); len(keys) != 1 || keys[0] != key {
		t.Fatalf("a replaced report is not due: %v", keys)
	}
	outcome, err = s.RejectReport(ctx, key, time.Now())
	if err != nil || outcome != ReportRejectedTerminal {
		t.Fatalf("second 400: %v %v", outcome, err)
	}
	state, count, _ = reportState(t, s, key)
	if state != "rejected_terminal" || count != 2 {
		t.Fatalf("after the second 400: %s %d", state, count)
	}
	if keys := dueKeys(t, s); len(keys) != 0 {
		t.Fatalf("a rejected_terminal report is still due: %v", keys)
	}
	// Further answers change nothing.
	if outcome, err = s.RejectReport(ctx, key, time.Now()); err != nil || outcome != ReportNotPending {
		t.Fatalf("a third 400: %v %v", outcome, err)
	}
}

// A replacement the core accepts is settled as today; a restart in between resumes at the replacement.
func TestAReplacedReportSurvivesARestartAndSettlesWhenAccepted(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := dir + "/state.sqlite3"
	s, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	const command = "cmd_1123456789abcdefghjkmnpqrs"
	if _, err = s.RecordReport(ctx, command, 0, "ordinary", successBody(1<<20)); err != nil {
		t.Fatal(err)
	}
	if outcome, err := s.RejectReport(ctx, OrdinaryReportKey(command), time.Now()); err != nil || outcome != ReportReplaced {
		t.Fatalf("%v %v", outcome, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if keys := dueKeys(t, s); len(keys) != 1 {
		t.Fatalf("after a restart the replacement is not due: %v", keys)
	}
	if err = s.AcknowledgeReport(ctx, OrdinaryReportKey(command), "applied"); err != nil {
		t.Fatal(err)
	}
	if state, count, body := reportState(t, s, OrdinaryReportKey(command)); state != "acknowledged" || count != 1 || body.Code != ResultRejectedCode {
		t.Fatalf("%s %d %+v", state, count, body)
	}
	if keys := dueKeys(t, s); len(keys) != 0 {
		t.Fatalf("a settled report is still due: %v", keys)
	}
}

// A 400 on a report that was already a failure (nothing to shrink), and other report kinds, are handled by the contract:
// the first ends in rejected_terminal at once; a reconciliation report is left alone.
func TestRejectReportOnAFailedOrOtherKindOfReport(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	const failed, reconcile = "cmd_2123456789abcdefghjkmnpqrs", "cmd_3123456789abcdefghjkmnpqrs"
	if _, err := s.RecordReport(ctx, failed, 0, "ordinary", ReportBody{Terminal: "failed", Code: "busy", Summary: "native busy"}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := s.RejectReport(ctx, OrdinaryReportKey(failed), time.Now()); err != nil || outcome != ReportRejectedTerminal {
		t.Fatalf("a failed report: %v %v", outcome, err)
	}
	if _, err := s.RecordReport(ctx, reconcile, 0, "reconciliation", ReportBody{Terminal: "outcome_unknown", Code: "state_unknown", Summary: "lost"}); err != nil {
		t.Fatal(err)
	}
	if outcome, err := s.RejectReport(ctx, ReconciliationReportKey(reconcile), time.Now()); err != nil || outcome != ReportNotPending {
		t.Fatalf("a reconciliation report: %v %v", outcome, err)
	}
	if state, count, _ := reportState(t, s, ReconciliationReportKey(reconcile)); state != "pending" || count != 0 {
		t.Fatalf("the reconciliation report changed: %s %d", state, count)
	}
}

// The v19 migration keeps every existing report, adds rejection_count at 0, accepts the new state, and leaves exactly the
// schema a fresh store has.
func TestMigrationToV19KeepsReportsAndMatchesAFreshStore(t *testing.T) {
	ctx := context.Background()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, statement := range []string{schemaV9, upgradeV10, upgradeV11, upgradeV12, upgradeV13, upgradeV14, upgradeV15, upgradeV16, upgradeV17, upgradeV18} {
		if _, err = db.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, row := range []struct{ key, command, state, application string }{
		{"rpt_ord_cmd_a", "cmd_a", "pending", ""}, {"rpt_ord_cmd_b", "cmd_b", "acknowledged", "applied"}} {
		var application any
		if row.application != "" {
			application = row.application
		}
		if _, err = db.ExecContext(ctx, `INSERT INTO operation_reports(report_key,command_id,kind,body_json,state,application,attempts,created_at) VALUES(?,?,'ordinary','{"terminal":"failed"}',?,?,3,?)`,
			row.key, row.command, row.state, application, now); err != nil {
			t.Fatal(err)
		}
	}
	before, err := managerSchemaObjects(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := canonicalManagerSchemas()
	if err != nil || !reflect.DeepEqual(before, canonical[18]) {
		t.Fatalf("the v18 starting point is not the canonical v18 schema: %v", err)
	}
	if _, err = db.ExecContext(ctx, upgradeV19); err != nil {
		t.Fatal(err)
	}
	after, err := managerSchemaObjects(ctx, db)
	if err != nil || !reflect.DeepEqual(after, canonical[19]) {
		t.Fatalf("the migrated schema differs from the canonical v19: %v", err)
	}
	var kept, zero int
	if err = db.QueryRow(`SELECT count(*),sum(rejection_count=0 AND attempts=3) FROM operation_reports`).Scan(&kept, &zero); err != nil || kept != 2 || zero != 2 {
		t.Fatalf("reports after the migration: %d kept, %d unchanged, %v", kept, zero, err)
	}
	if _, err = db.ExecContext(ctx, `UPDATE operation_reports SET state='rejected_terminal',next_attempt_at=NULL WHERE report_key='rpt_ord_cmd_a'`); err != nil {
		t.Fatalf("the new state is refused: %v", err)
	}
	if _, err = db.ExecContext(ctx, `UPDATE operation_reports SET state='bogus' WHERE report_key='rpt_ord_cmd_a'`); err == nil {
		t.Fatal("an unknown state was accepted")
	}
	var indexes int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='index' AND name IN ('operation_reports_ordinary','operation_reports_recovery','operation_reports_due')`).Scan(&indexes); err != nil || indexes != 3 {
		t.Fatalf("report indexes after the migration: %d %v", indexes, err)
	}
}
