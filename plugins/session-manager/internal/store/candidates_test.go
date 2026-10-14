package store

import (
	"context"
	"testing"
)

// Each state follows the identity ReserveBinding refuses: the exact adapter,
// subject namespace and native locator.
func TestEnrollmentCandidateStatesFollowTheIdentityRule(t *testing.T) {
	ctx := context.Background()
	s := testStore(t, testProjectID)
	inRoom := managed(t, s, "cmd_candidate_room")
	removed := managed(t, s, "cmd_candidate_removed")
	if _, _, err := s.AdmitRemoval(ctx, "ctl_candidate_removed", removed.ID, "operator", keepOptions, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.CreateSpawn(ctx, spawn("cmd_candidate_creating")); err != nil {
		t.Fatal(err)
	}
	beginThreadStart(t, s, "cmd_candidate_creating")
	if err := s.SetNativeIdentity(ctx, "cmd_candidate_creating", "codex", "thread-creating"); err != nil {
		t.Fatal(err)
	}
	reserved := reservationRequest("cmd_candidate_reserved")
	reserved.Operation, reserved.NativeLocator = "worker.enroll", "thread-reserved"
	if _, _, err := s.ReserveBinding(ctx, reserved); err != nil {
		t.Fatal(err)
	}
	locators := []string{inRoom.NativeLocator, removed.NativeLocator, "thread-creating", "thread-reserved", "thread-free"}
	states, err := s.EnrollmentCandidateStates(ctx, "codex-app-server", "codex", locators)
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 4 || states[inRoom.NativeLocator] != (CandidateState{State: CandidateInRoom, MemberID: inRoom.MemberID}) ||
		states[removed.NativeLocator].State != CandidateRemoved || states["thread-creating"].State != CandidateAdding ||
		states["thread-reserved"].State != CandidateAdding {
		t.Fatalf("states=%+v", states)
	}
	for _, scope := range [][2]string{{"opencode-service", "codex"}, {"codex-app-server", "opencode"}} {
		other, err := s.EnrollmentCandidateStates(ctx, scope[0], scope[1], locators)
		if err != nil || len(other) != 0 {
			t.Fatalf("scope %v states=%+v err=%v", scope, other, err)
		}
	}
	if empty, err := s.EnrollmentCandidateStates(ctx, "codex-app-server", "codex", nil); err != nil || len(empty) != 0 {
		t.Fatalf("empty page states=%+v err=%v", empty, err)
	}
}
