package chat

import (
	"errors"
	"testing"
)

func TestCoordinatorDismissalAuthority(t *testing.T) {
	room := newRoomFixture(t)
	coordinator := mustAttachAgent(t, room, "dismiss-coordinator")
	worker := mustAttachAgent(t, room, "dismiss-worker")
	target := mustAttachAgent(t, room, "dismiss-target")
	if _, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID, coordinator.Member.Revision, ProfileCoordinator); err != nil {
		t.Fatal(err)
	}
	if _, err := dismissMember(room, ActorFromSession(worker.Issued.Session), target.Member.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker dismissal = %v", err)
	}
	if _, err := dismissMember(room, ActorFromSession(coordinator.Issued.Session), room.boot.Human.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("human dismissal = %v", err)
	}
	if _, err := dismissMember(room, ActorFromSession(coordinator.Issued.Session), target.Member.ID); err != nil {
		t.Fatal(err)
	}
}
