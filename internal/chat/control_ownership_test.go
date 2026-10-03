package chat

import (
	"errors"
	"testing"
)

func TestManagedControlAcquisitionReplayCannotCrossNewOwner(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	subject := AgentSubject{Namespace: "codex", Value: "exact-native-owner"}
	before, err := room.repo.InspectManagedControl(room.ctx, manager, subject)
	if err != nil || before.MemberID != "" || before.Owner != nil {
		t.Fatalf("inspect %#v %v", before, err)
	}
	request := ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "binding-1", AcquisitionID: "acquire-1/1"}
	first, err := room.repo.ClaimManagedControl(room.ctx, manager, request)
	if err != nil || first.Owner.Revision != 1 {
		t.Fatalf("claim %#v %v", first, err)
	}
	replay, err := room.repo.ClaimManagedControl(room.ctx, manager, request)
	if err != nil || replay.MemberID != first.MemberID || *replay.Owner != *first.Owner {
		t.Fatalf("replay %#v %v", replay, err)
	}
	attachment := AgentSessionRequest{Subject: subject, DisplayName: "Owned", AdapterID: "codex-app-server", AdapterVersion: "1"}
	if _, err := room.repo.IssueAgentSession(room.ctx, attachment); !errors.Is(err, ErrMemberAlreadyOnline) {
		t.Fatalf("offline claimed writer bypass: %v", err)
	}
	manager.BindingID, manager.AcquisitionID, manager.OwnershipRevision = first.Owner.BindingID, first.Owner.AcquisitionID, first.Owner.Revision
	attachment.ManagedOwner = &manager
	attached, err := room.repo.IssueAgentSession(room.ctx, attachment)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, attached.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	release := ManagedControlReleaseRequest{MemberID: first.MemberID, Owner: *first.Owner}
	for i := 0; i < 2; i++ {
		if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, release); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, request); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("released claim revived: %v", err)
	}
	request.AcquisitionID = "acquire-2/2"
	request.ExpectedRevision = 1
	second, err := room.repo.ClaimManagedControl(room.ctx, manager, request)
	if err != nil || second.MemberID != first.MemberID || second.Owner.Revision != 2 {
		t.Fatalf("new claim %#v %v", second, err)
	}
	if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, release); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("old release cleared new owner: %v", err)
	}
	if _, err := room.repo.IssueAgentSession(room.ctx, attachment); !errors.Is(err, ErrSessionFence) {
		t.Fatalf("old attachment crossed new owner: %v", err)
	}
	current, err := room.repo.InspectManagedControl(room.ctx, manager, subject)
	if err != nil || *current.Owner != *second.Owner {
		t.Fatalf("owner changed %#v %v", current, err)
	}
}

func TestManagedControlClaimRaceHasOneWinner(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	errorsCh := make(chan error, 2)
	for _, id := range []string{"acquire-A", "acquire-B"} {
		go func(id string) {
			_, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: AgentSubject{Namespace: "codex", Value: "one-writer"}, DisplayName: "Owned", BindingID: "binding", AcquisitionID: id})
			errorsCh <- err
		}(id)
	}
	a, b := <-errorsCh, <-errorsCh
	if (a == nil) == (b == nil) || (a != nil && !errors.Is(a, ErrConflict)) || (b != nil && !errors.Is(b, ErrConflict)) {
		t.Fatalf("race %v / %v", a, b)
	}
}
