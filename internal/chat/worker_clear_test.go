package chat

import (
	"errors"
	"testing"
	"time"
)

func TestQuotaClearReplacesNativeSubjectKeepsMemberAndMetadata(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	old := AgentSubject{Namespace: "claude", Value: "old-native"}
	original, err := claimRegistered(t, room, actor, ManagedControlClaimRequest{Subject: old, DisplayName: "Same worker", BindingID: "quota-binding", AcquisitionID: "original"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, actor, ManagedControlReleaseRequest{MemberID: original.MemberID, Owner: *original.Owner}); err != nil {
		t.Fatal(err)
	}
	authority := seedEffectCommand(t, room, actor, "worker.clear")
	changed, err := room.repo.ClaimManagedControl(room.ctx, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "claude", Value: "new-native"}, DisplayName: "Unwanted replacement name", BindingID: "quota-binding", AcquisitionID: "cleared", ExpectedRevision: original.Owner.Revision, EffectAuthority: authority})
	if err != nil || changed.MemberID != original.MemberID || changed.Owner == nil || changed.Owner.Revision != original.Owner.Revision+1 {
		t.Fatalf("clear=%+v err=%v", changed, err)
	}
	member, err := room.repo.GetMember(room.ctx, changed.MemberID)
	if err != nil || member.DisplayName != "Same worker" || member.ConnectorSubjectValue != "new-native" {
		t.Fatalf("member=%+v err=%v", member, err)
	}
	oldLookup, err := room.repo.InspectManagedControl(room.ctx, actor, old)
	if err != nil || oldLookup.MemberID != "" {
		t.Fatalf("old subject still resumes member: %+v %v", oldLookup, err)
	}
}

func TestQuotaAcquireFreshOnlyAfterSuccessfulClearedBoundary(t *testing.T) {
	for _, terminal := range []string{"succeeded", "failed"} {
		t.Run(terminal, func(t *testing.T) {
			room := newRoomFixture(t)
			actor := installManagedServiceFixture(t, room)
			original, err := claimRegistered(t, room, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "claude", Value: "old-native"}, DisplayName: "Worker", BindingID: "quota-binding", AcquisitionID: "original"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.ReleaseManagedControl(room.ctx, actor, ManagedControlReleaseRequest{MemberID: original.MemberID, Owner: *original.Owner}); err != nil {
				t.Fatal(err)
			}
			room.clock.Advance(time.Second)
			clear := seedEffectCommand(t, room, actor, "worker.clear")
			var result any
			code, summary := "worker_busy", "worker is busy"
			if terminal == "succeeded" {
				result = `{"native_conversation_id":null,"cleared":true,"controller_state":"none","restart_failure":{"code":"setup_required","detail":"app unavailable"}}`
				code, summary = "succeeded", "Conversation cleared; automatic restart failed"
			}
			if _, err := room.store.DB().Exec(`UPDATE plugin_service_commands SET state=?,arguments_json='{"binding_id":"quota-binding"}',result_json=?,terminal_code=?,terminal_summary=?,reporting_session_id=?,terminal_at_us=updated_at_us WHERE command_id=?`, terminal, result, code, summary, actor.SessionID, clear.CommandID); err != nil {
				t.Fatal(err)
			}
			authority := seedEffectCommand(t, room, actor, "controller.acquire")
			changed, err := room.repo.ClaimManagedControl(room.ctx, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "claude", Value: "fresh-native"}, DisplayName: "Worker", BindingID: "quota-binding", AcquisitionID: "after-clear", ExpectedRevision: original.Owner.Revision, EffectAuthority: authority})
			if terminal == "failed" {
				if !errors.Is(err, ErrBindingConflict) {
					t.Fatalf("failed Clear granted replacement: result=%+v error=%v", changed, err)
				}
			} else if err != nil || changed.MemberID != original.MemberID {
				t.Fatalf("completed boundary refused fresh acquire: result=%+v error=%v", changed, err)
			}
		})
	}
}

func TestQuotaOrdinaryAcquireCannotChangePinnedConversation(t *testing.T) {
	room := newRoomFixture(t)
	actor := installManagedServiceFixture(t, room)
	original, err := claimRegistered(t, room, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "claude", Value: "old-native"}, DisplayName: "Worker", BindingID: "quota-binding", AcquisitionID: "original"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, actor, ManagedControlReleaseRequest{MemberID: original.MemberID, Owner: *original.Owner}); err != nil {
		t.Fatal(err)
	}
	authority := seedEffectCommand(t, room, actor, "controller.acquire")
	_, err = room.repo.ClaimManagedControl(room.ctx, actor, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "claude", Value: "wrong-native"}, DisplayName: "Worker", BindingID: "quota-binding", AcquisitionID: "wrong", ExpectedRevision: original.Owner.Revision, EffectAuthority: authority})
	if !errors.Is(err, ErrBindingConflict) {
		t.Fatalf("unrequested replacement=%v", err)
	}
}
