package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestReviewB4PartialKeepSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	s := verifiedStore(t)
	b := ownedConversation(t, s, "cmd_restart_partial_keep", "thread-restart-partial-keep")
	const control = "ctl_restart_partial_keep"
	removeWith(t, s, control, b, ConversationKeep)
	worker, err := s.LinkResource(ctx, control, 1, ResourceProcess, "unproved-worker-restart", ActionStop)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CloseUnresolved(ctx, control, 1, worker, CloseUnresolvedConfirmation); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishRemoval(ctx, control, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	var seq int
	var name, path string
	if err := s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, path, testProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopened.SetDispositionSupport(func(string, string) bool { return true })
	result, err := reopened.FinishRemoval(ctx, control, json.RawMessage(`{}`))
	if err != nil || result.Outcome != "partial" {
		t.Fatalf("restart replay = %+v %v", result, err)
	}
	o := ownership(t, reopened, b.NativeLocator)
	if o.State != OwnershipOwned || o.BindingID != b.ID {
		t.Fatalf("restart ownership = %+v", o)
	}
	if _, _, err := reopened.AdmitDispositionUpgrade(ctx, control, 1, o.Revision, ConversationDelete); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("restart upgrade = %v", err)
	}
	if _, _, _, err := reopened.CreateEnroll(ctx, scopedEnroll("cmd_restart_successor", b.NativeLocator)); !errors.Is(err, ErrResourceFenced) {
		t.Fatalf("restart adoption = %v", err)
	}
}
