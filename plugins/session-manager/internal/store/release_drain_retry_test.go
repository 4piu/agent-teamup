package store

import (
	"context"
	"errors"
	"testing"
)

func TestReleaseIdleEvidenceOnlyRepairsIncompleteDrainTurnProjection(t *testing.T) {
	for _, test := range []struct {
		name, failure, turn, controller string
		evidence                        bool
		wantError                       bool
	}{
		{"working retry", "delivery_drain_incomplete", "working", "ready", true, false},
		{"unknown turn retry", "delivery_drain_incomplete", "unknown", "ready", true, false},
		{"missing observation", "delivery_drain_incomplete", "working", "ready", false, true},
		{"different failure", "provider_unavailable", "working", "ready", true, true},
		{"unknown controller", "delivery_drain_incomplete", "unknown", "unknown", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := testStore(t, testProjectID)
			binding := managed(t, state, "cmd_spawn")
			if _, _, _, err := state.Reserve(context.Background(), MutationRequest{CommandID: "cmd_first", InputDigest: digest("first"), BindingID: binding.ID, Operation: "controller.release", ExpectedRevision: binding.Revision}); err != nil {
				t.Fatal(err)
			}
			failed, err := state.Complete(context.Background(), "cmd_first", "failed", Patch{TurnState: &test.turn, FailureCode: test.failure, FailureSummary: "fixture native controller retained"})
			if err != nil {
				t.Fatal(err)
			}
			if test.controller == "unknown" {
				if _, err := state.db.Exec(`UPDATE bindings SET controller_state='unknown' WHERE id=?`, binding.ID); err != nil {
					t.Fatal(err)
				}
			}
			request := MutationRequest{CommandID: "cmd_retry", InputDigest: digest("retry"), BindingID: binding.ID, Operation: "controller.release", ExpectedRevision: failed.Revision, ReleaseIdleObserved: test.evidence}
			_, journal, _, err := state.Reserve(context.Background(), request)
			if test.wantError {
				if !errors.Is(err, ErrUnsafeState) {
					t.Fatalf("reserve=%v", err)
				}
				return
			}
			if err != nil || journal.TargetRevision != failed.Revision {
				t.Fatalf("journal=%+v err=%v", journal, err)
			}
			_, replayed, replay, err := state.Reserve(context.Background(), request)
			if err != nil || !replay || replayed.TargetRevision != failed.Revision {
				t.Fatalf("replay=%+v %t %v", replayed, replay, err)
			}
		})
	}
}
