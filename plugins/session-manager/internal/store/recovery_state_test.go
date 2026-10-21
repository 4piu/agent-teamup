package store

import (
	"context"
	"testing"
	"time"
)

// journalAt inserts a controller journal with the given order and outcome.
func journalAt(t *testing.T, s *Store, b Binding, id, operation, origin, terminal, source string, target int64, code, summary string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := s.db.Exec(`INSERT INTO journals(command_id,input_digest,operation,binding_id,target_revision,phase,terminal,failure_code,failure_summary,origin,source_acquisition_id,created_at,updated_at)
VALUES(?,?,?,?,?,'terminal',?,?,?,?,?,?,?)`, id, "digest-"+id, operation, b.ID, target, terminal, code, summary, origin, nullIfEmpty(source), now, now); err != nil {
		t.Fatal(err)
	}
}

func nullIfEmpty(value string) any {
	if value == "" {
		return nil
	}
	return value
}

func recoveryOf(t *testing.T, s *Store, b Binding) *Recovery {
	t.Helper()
	states, err := s.RecoveryStates(context.Background(), []string{b.ID})
	if err != nil {
		t.Fatal(err)
	}
	return states[b.ID]
}

// C-1: a failed automatic restart is outstanding until a later successful acquire or release; an older failure never
// comes back; a restart of an older source acquisition does not count.
func TestRecoveryStateFollowsTheJournalOrder(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	b := managed(t, s, "cmd_recovery_state")
	if _, err := s.db.ExecContext(ctx, `UPDATE bindings SET desired_source_acquisition_id='acq_current' WHERE id=?`, b.ID); err != nil {
		t.Fatal(err)
	}
	if got := recoveryOf(t, s, b); got != nil {
		t.Fatalf("a binding with no recovery shows %+v", got)
	}
	journalAt(t, s, b, "cmd_manager_recovery_a", "controller.acquire", JournalOriginManagerRecovery, "failed", "acq_current", 100, "provider_unavailable", "Claude: OAuth session expired")
	got := recoveryOf(t, s, b)
	if got == nil || got.State != "failed" || got.Code != "provider_unavailable" || got.Summary != "Claude: OAuth session expired" || got.At == "" {
		t.Fatalf("failed recovery = %+v", got)
	}
	// A later release that succeeded (even one that found nothing to do) settles it.
	journalAt(t, s, b, "cmd_release_1", "controller.release", "core_command", "succeeded", "", 105, "", "")
	if got := recoveryOf(t, s, b); got != nil {
		t.Fatalf("after a successful release = %+v", got)
	}
	// An older failure never reappears after a newer acquisition, and a failed release does not bring it back.
	journalAt(t, s, b, "cmd_resume_1", "controller.acquire", "core_command", "succeeded", "", 110, "", "")
	journalAt(t, s, b, "cmd_release_2", "controller.release", "core_command", "failed", "", 115, "busy", "busy")
	if got := recoveryOf(t, s, b); got != nil {
		t.Fatalf("after a Resume = %+v", got)
	}
	// A new failed recovery of the current source is outstanding again; one of an older source is not.
	journalAt(t, s, b, "cmd_manager_recovery_old", "controller.acquire", JournalOriginManagerRecovery, "failed", "acq_older", 120, "x", "older acquisition")
	if got := recoveryOf(t, s, b); got != nil {
		t.Fatalf("a failed recovery of an older source acquisition = %+v", got)
	}
	journalAt(t, s, b, "cmd_manager_recovery_b", "controller.acquire", JournalOriginManagerRecovery, "outcome_unknown", "acq_current", 125, "state_unknown", "")
	got = recoveryOf(t, s, b)
	if got == nil || got.State != "uncertain" || got.Code != "state_unknown" || got.Summary == "" {
		t.Fatalf("uncertain recovery = %+v", got)
	}
	// A later recovery attempt that is not a failure takes the place of the failed one; a tie in the revision falls to the journal ID.
	journalAt(t, s, b, "cmd_manager_recovery_c", "controller.acquire", JournalOriginManagerRecovery, "failed", "acq_current", 125, "provider_unavailable", "same revision, later ID")
	if got := recoveryOf(t, s, b); got == nil || got.Summary != "same revision, later ID" {
		t.Fatalf("tie broken by journal ID = %+v", got)
	}
}

// One query answers any number of bindings, and a binding that was never recovered is absent.
func TestRecoveryStatesAnswerSeveralBindingsTogether(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	first := managed(t, s, "cmd_recovery_one")
	second := managed(t, s, "cmd_recovery_two")
	for _, b := range []Binding{first, second} {
		if _, err := s.db.ExecContext(ctx, `UPDATE bindings SET desired_source_acquisition_id='acq_'||id WHERE id=?`, b.ID); err != nil {
			t.Fatal(err)
		}
	}
	journalAt(t, s, first, "cmd_manager_recovery_one", "controller.acquire", JournalOriginManagerRecovery, "failed", "acq_"+first.ID, 50, "provider_unavailable", "first failed")
	states, err := s.RecoveryStates(ctx, []string{first.ID, second.ID})
	if err != nil || len(states) != 1 || states[first.ID] == nil || states[second.ID] != nil {
		t.Fatalf("states = %+v err=%v", states, err)
	}
	if none, err := s.RecoveryStates(ctx, nil); err != nil || len(none) != 0 {
		t.Fatalf("no bindings = %+v err=%v", none, err)
	}
}
