package chat

import (
	"errors"
	"testing"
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
