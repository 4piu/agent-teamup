package store

import (
	"context"
	"encoding/json"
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
		{"definite startup failure", "starting", "succeeded", "none"},
		{"busy before clearing", "ready", "failed", "ready"},
		{"uncertain startup", "starting", "outcome_unknown", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := transitionBinding()
			before.NativeLocator = ""
			before.ControllerState = tc.controller
			patch := Patch{}
			if tc.terminal == "succeeded" {
				patch.ClearRestartFailure = &ClearRestartFailure{Code: "setup_required", Detail: "app unavailable"}
			}
			got, err := completeTransition(before, Journal{Operation: "worker.clear", Origin: JournalOriginCoreCommand}, tc.terminal, patch)
			if err != nil || got.binding.ControllerState != tc.want || got.binding.NativeLocator != "" || got.binding.MemberID != before.MemberID || got.journalTerminal != tc.terminal {
				t.Fatalf("completion=%+v error=%v", got, err)
			}
		})
	}
}

func TestQuotaClearRestartFailureRetainsOnlyCurrentClaimedConversation(t *testing.T) {
	journal := Journal{CommandID: "cmd_clear", TargetRevision: 3, Operation: "worker.clear"}
	for _, claimed := range []bool{false, true} {
		before := transitionBinding()
		before.NativeLocator, before.ControllerState = "created-native", "starting"
		before.ControlOwner = &ControlOwner{BindingID: before.ID, AcquisitionID: "older-acquisition", ControlMode: "byoc"}
		if claimed {
			before.ControlOwner.AcquisitionID = AcquisitionID(journal)
		}
		got, err := completeTransition(before, journal, "succeeded", Patch{ClearRestartFailure: &ClearRestartFailure{Code: "context_mismatch", Detail: "could not bind"}})
		want := ""
		if claimed {
			want = before.NativeLocator
		}
		if err != nil || got.binding.NativeLocator != want || got.binding.ControllerState != "none" || got.binding.DesiredRunning {
			t.Fatalf("claimed=%v completion=%+v error=%v", claimed, got, err)
		}
	}
}

func TestQuotaClearRestartFailureRequiresDurableBoundaryAndReportsSuccess(t *testing.T) {
	s := testStore(t, testProjectID)
	ctx := context.Background()
	before := managed(t, s, "cmd_old")
	request := MutationRequest{CommandID: "cmd_clear_restart", InputDigest: digest("clear-restart"), BindingID: before.ID, Operation: "worker.clear", ExpectedRevision: before.Revision}
	if _, _, _, err := s.Reserve(ctx, request); err != nil {
		t.Fatal(err)
	}
	patch := Patch{ClearRestartFailure: &ClearRestartFailure{Code: "setup_required", Detail: "app unavailable"}}
	if _, err := s.Complete(ctx, request.CommandID, "succeeded", patch); !errors.Is(err, ErrUnsafeState) {
		t.Fatalf("pre-boundary restart result=%v", err)
	}
	if _, err := s.ClearConversation(ctx, request.CommandID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.Advance(ctx, request.CommandID, "reserved", "thread_start_requested"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetNativeIdentity(ctx, request.CommandID, before.SubjectNamespace, "failed-restart-native"); err != nil {
		t.Fatal(err)
	}
	done, err := s.Complete(ctx, request.CommandID, "succeeded", patch)
	if err != nil || done.ControllerState != "none" || done.NativeLocator != "" || done.DesiredRunning || done.LastFailure == nil || done.LastFailure.Code != "setup_required" {
		t.Fatalf("cleared=%+v error=%v", done, err)
	}
	journal, found, err := s.Journal(ctx, request.CommandID)
	var result ClearResult
	if err != nil || !found || journal.Terminal != "succeeded" || journal.FailureCode != "" || journal.FailureSummary != "" || json.Unmarshal(journal.Result, &result) != nil || !result.Cleared || result.RestartFailure == nil || result.RestartFailure.Code != "setup_required" || result.ControllerState != "none" || result.NativeConversationID != nil {
		t.Fatalf("journal=%+v result=%+v error=%v", journal, result, err)
	}
	sessions, err := s.ConversationSessions(ctx, before.ID)
	if err != nil || len(sessions) != 2 || sessions[0] != "failed-restart-native" || sessions[1] != before.NativeLocator {
		t.Fatalf("retired restart history=%v error=%v", sessions, err)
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
