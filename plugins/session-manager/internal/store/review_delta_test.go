package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReviewDeltaD9RemovalStaysPartial(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_d9_finish")
	id, err := s.LinkResource(ctx, "ctl_d9_finish", 1, ResourceProcess, "pid:closed@boot", ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, "ctl_d9_finish", 1, id, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkControlCoreRetired(ctx, "ctl_d9_finish"); err != nil {
		t.Fatal(err)
	}
	c, err := s.FinishRemoval(ctx, "ctl_d9_finish", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.Outcome != "partial" {
		t.Fatalf("D9-closed link finished as %q, want partial", c.Outcome)
	}
}

func TestReviewDeltaOldArchiveProofCannotFinalizeUncertainEffect(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	cleanupControl(t, s, "ctl_old_proof")
	resource, err := s.LinkResource(ctx, "ctl_old_proof", 1, ResourceNativeSession, "codex|store|thread", ActionArchive)
	if err != nil {
		t.Fatal(err)
	}
	old, err := s.BeginAttempt(ctx, resource, ActionArchive, "observation")
	if err != nil {
		t.Fatal(err)
	}
	effect, err := s.BeginAttempt(ctx, resource, ActionArchive, "effect")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, effect.ID, "uncertain", false, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAttempt(ctx, old.ID, "succeeded", true, json.RawMessage(`{"archived":true}`)); err != nil {
		t.Fatal(err)
	}
	outcome, err := s.FinalizeObligation(ctx, "ctl_old_proof", 1, json.RawMessage(`{}`))
	if !errors.Is(err, ErrCleanupPending) {
		t.Fatalf("old proof finalized obligation with newer uncertain effect: outcome=%s err=%v", outcome, err)
	}
}
