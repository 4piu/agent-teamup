package chat

import (
	"errors"
	"testing"
)

func seedEffectCommand(t *testing.T, room *roomFixture, actor ManagedServiceActor, operation string) EffectAuthority {
	t.Helper()
	id := mustGenerateID(t, "cmd")
	now := room.clock.Now().UnixMicro()
	_, err := room.store.DB().Exec(`INSERT INTO plugin_service_commands(
command_id,service_id,service_session_id,operation_id,operation_version,operation_destructive,
arguments_json,result_schema_json,requester_role,requester_scope,idempotency_key,request_digest_sha256,
state,revision,created_at_us,updated_at_us,dispatched_at_us)
VALUES(?,?,?,?,1,1,'{}','{}','operator','operator',?,?,'dispatched',2,?,?,?)`,
		id, actor.ServiceID, actor.SessionID, operation, id, make([]byte, 32), now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	return EffectAuthority{CommandID: id, Epoch: 1}
}

func TestEffectAuthorityIsCheckedBeforeBindingReplay(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	authority := seedEffectCommand(t, room, actor, "worker.spawn")
	req := BindingRegistrationRequest{Mode: BindingRegisterNew, BindingID: "binding-authority", Origin: "spawn", CommandID: authority.CommandID, EffectAuthority: authority}
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, req); err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`UPDATE plugin_service_commands SET state='cancelling',effect_epoch=2,effect_cutoff_reason='cancel',revision=revision+1,updated_at_us=updated_at_us+1 WHERE command_id=?`, authority.CommandID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("cut off replay = %v", err)
	}
}

func TestControlOwnerPersistsAndComparesEffectAuthority(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	spawn := seedEffectCommand(t, room, actor, "worker.spawn")
	if _, err := room.repo.RegisterWorkerBinding(room.ctx, actor, BindingRegistrationRequest{Mode: BindingRegisterNew, BindingID: "binding-owner-authority", Origin: "spawn", CommandID: spawn.CommandID, EffectAuthority: spawn}); err != nil {
		t.Fatal(err)
	}
	acquire := seedEffectCommand(t, room, actor, "controller.acquire")
	req := ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "authority-owner"}, DisplayName: "Worker", BindingID: "binding-owner-authority", AcquisitionID: "acquire-authority", EffectAuthority: acquire}
	claimed, err := room.repo.ClaimManagedControl(room.ctx, actor, req)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.Owner == nil || claimed.Owner.EffectAuthority != acquire {
		t.Fatalf("owner = %#v", claimed.Owner)
	}
	req.EffectAuthority = spawn
	if _, err := room.repo.ClaimManagedControl(room.ctx, actor, req); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed authority replay = %v", err)
	}
}
