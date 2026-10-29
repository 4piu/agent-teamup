package chat

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestManagedDismissAdmitsRemoveKeepAndReplaysBeforeRevision(t *testing.T) {
	room := newRoomFixture(t)
	host, _ := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "dismiss-managed")
	member, err := room.repo.GetMember(room.ctx, created.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	// Remove remains admissible while its host is offline.
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_sessions SET status='revoked',closed_at_us=?,close_code='test' WHERE service_id=?`, room.clock.Now().UnixMicro(), host.HostID); err != nil {
		t.Fatal(err)
	}
	calls := 0
	room.repo.onMemberDismissed = func(id string) {
		calls++
		current, err := room.repo.GetMember(room.ctx, id)
		if err != nil || current.Membership != MemberDismissed {
			t.Errorf("hook = %+v, %v", current, err)
		}
	}
	request := dismissRequest(member, "legacy-dismiss", true)
	first, err := room.repo.DismissMember(room.ctx, room.actor, request)
	if err != nil {
		t.Fatalf("managed dismiss = %v", err)
	}
	history, err := room.repo.ListWorkerCommands(room.ctx, room.actor, member.ID, 50, "")
	if err != nil || len(history.Items) != 2 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	var command WorkerCommand
	for _, item := range history.Items {
		if item.Kind == "remove" {
			command = item
		}
	}
	if command.Kind != "remove" || command.State != "pending" || string(command.Args) != `{"conversation":"keep"}` {
		t.Fatalf("remove = %+v", command)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM member_dismissals WHERE member_id=? AND command_id=? AND kind='remove' AND actor_scope=? AND delete_native_session=0`, 1, member.ID, command.CommandID, actorScope(room.actor))
	assertCount(t, room.store.DB(), `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name='control_outbox'`, 0)
	var response map[string]any
	if err := json.Unmarshal(first.Response, &response); err != nil {
		t.Fatal(err)
	}
	if response["command_id"] != command.CommandID || response["cleanup"] != nil {
		t.Fatalf("receipt = %s", first.Response)
	}
	replay, err := room.repo.DismissMember(room.ctx, room.actor, request)
	if err != nil || !replay.Replayed || string(replay.Response) != string(first.Response) || calls != 1 {
		t.Fatalf("replay = %+v, %v, hooks=%d", replay, err, calls)
	}
	request.IdempotencyKey = "new-after-removal"
	requireWorkerError(t, func() error { _, err := room.repo.DismissMember(room.ctx, room.actor, request); return err }(), "member_removed")
}

func TestManagedDismissCommandAndCutoffRollbackTogether(t *testing.T) {
	room := newRoomFixture(t)
	host, _ := installWorkerHost(t, room)
	created := createTestWorker(t, room, host, "dismiss-rollback")
	member, err := room.repo.GetMember(room.ctx, created.MemberID)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("cutoff failed")
	room.repo.cutoffFault = func(step string) error {
		if step == "event" {
			return injected
		}
		return nil
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(member, "rollback", false)); !errors.Is(err, injected) {
		t.Fatalf("dismiss = %v", err)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM worker_commands WHERE kind='remove'`, 0)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM member_dismissals`, 0)
	assertCount(t, room.store.DB(), `SELECT count(*) FROM member_control_requests`, 0)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM members WHERE member_id=? AND status='active'`, 1, member.ID)
}

func TestBYOCDismissDeletionOptionIsNotApplied(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "byoc-delete-option")
	first, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "byoc-delete", true))
	if err != nil || first.Result != DismissalOptionNotApplied || first.Member.Membership != MemberDismissed {
		t.Fatalf("dismiss = %+v, %v", first, err)
	}
	var response map[string]any
	if err := json.Unmarshal(first.Response, &response); err != nil {
		t.Fatal(err)
	}
	if _, ok := response["command_id"]; !ok || response["command_id"] != nil || response["cleanup"] != nil {
		t.Fatalf("receipt = %s", first.Response)
	}
	assertCount(t, room.store.DB(), `SELECT count(*) FROM worker_commands`, 0)
	if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); err == nil {
		t.Fatal("dismissed connector stayed authenticated")
	}
}
