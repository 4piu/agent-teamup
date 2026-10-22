package store

import (
	"context"
	"errors"
	"testing"
)

func TestQuotaControlRequiresIdleUnreservedWorker(t *testing.T) {
	idle := Binding{BindingState: "managed", ConversationState: "available", ControllerState: "ready", TurnState: "idle", NativeLocator: "old", MemberID: "member", PauseState: "none"}
	for _, op := range []string{"worker.clear", "worker.compact"} {
		if err := safeFor(op, idle); err != nil {
			t.Fatal(err)
		}
		busy := idle
		busy.TurnState = "working"
		if err := safeFor(op, busy); err == nil {
			t.Fatalf("%s admitted a working worker", op)
		}
		reserved := idle
		reserved.ActiveCommandID = "another"
		if err := safeFor(op, reserved); err == nil {
			t.Fatalf("%s admitted a reserved worker", op)
		}
	}
	paused := idle
	paused.PauseState = "paused"
	paused.ControllerState = "none"
	if err := safeFor("worker.clear", paused); err != nil {
		t.Fatalf("paused clear=%v", err)
	}
}

func TestQuotaClearFailurePreservesTheClearedBoundaryAndFailureEvidence(t *testing.T) {
	for _, tc := range []struct{ name, controller, terminal, want string }{
		{"definite startup failure", "starting", "failed", "none"},
		{"busy before clearing", "ready", "failed", "ready"},
		{"uncertain startup", "starting", "outcome_unknown", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := transitionBinding()
			before.NativeLocator = ""
			before.ControllerState = tc.controller
			got, err := completeTransition(before, Journal{Operation: "worker.clear", Origin: JournalOriginCoreCommand}, tc.terminal, Patch{})
			if err != nil || got.binding.ControllerState != tc.want || got.binding.NativeLocator != "" || got.binding.MemberID != before.MemberID || got.journalTerminal != tc.terminal {
				t.Fatalf("completion=%+v error=%v", got, err)
			}
		})
	}
}

func TestQuotaClearPausedArchiveSurvivesTurnRetentionAndRefusesOldIdentity(t *testing.T) {
	s := testStore(t, testProjectID)
	ctx := context.Background()
	before := managed(t, s, "cmd_old")
	if _, err := s.db.Exec(`UPDATE bindings SET controller_state='none',pause_state='paused' WHERE id=?`, before.ID); err != nil {
		t.Fatal(err)
	}
	request := MutationRequest{CommandID: "cmd_clear", InputDigest: digest("clear"), BindingID: before.ID, Operation: "worker.clear", ExpectedRevision: before.Revision}
	if _, _, _, err := s.Reserve(ctx, request); err != nil {
		t.Fatal(err)
	}
	cleared, err := s.ClearConversation(ctx, request.CommandID, false)
	if err != nil {
		t.Fatal(err)
	}
	if cleared.MemberID != before.MemberID || cleared.NativeLocator != "" || cleared.PauseState != "paused" {
		t.Fatalf("cleared=%+v", cleared)
	}
	if _, err := s.db.Exec(`DELETE FROM manager_turns WHERE binding_id=?`, before.ID); err != nil {
		t.Fatal(err)
	}
	sessions, err := s.ConversationSessions(ctx, before.ID)
	if err != nil || len(sessions) != 1 || sessions[0] != before.NativeLocator {
		t.Fatalf("history=%v error=%v", sessions, err)
	}
	if err := s.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNativeIdentity(ctx, request.CommandID, before.SubjectNamespace, before.NativeLocator); !errors.Is(err, ErrIdentity) {
		t.Fatalf("old identity reused: %v", err)
	}
}
