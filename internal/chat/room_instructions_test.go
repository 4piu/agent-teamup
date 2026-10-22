package chat

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultRoomInstructionsExact(t *testing.T) {
	const want = `A message can wake each agent you address and cost that agent a model turn. So:
1. Send only assignments, results, decisions, blockers, or questions that need an answer.
2. Lead with the outcome and keep it short. Point to evidence by path or ID; don't paste logs.
3. Address only the members who must act.
4. One message per decision or result; combine related points.
5. No thanks, "agreed", "received" or "standing by" replies. Acknowledge messages with the tool, after handling them.
6. Use priority only when a delay would cause harm.
7. Wait for the wake; don't keep checking the inbox.
8. Read a full message only when the excerpt isn't enough.
9. Continue authorized work without asking again. Report failures and needed handoffs.
10. If you have persistent memory for this room, save the newest revision of these rules there, replacing only this room's older copy.`
	if DefaultRoomInstructions != want {
		t.Fatalf("default room instructions differ from the approved literal:\n got %q\nwant %q", DefaultRoomInstructions, want)
	}
}

func TestRoomInstructionsDefaultEditClearAndReopen(t *testing.T) {
	room := newRoomFixture(t)
	initial, err := room.repo.RoomInstructions(room.ctx)
	if err != nil || initial.RoomID != testProjectID || initial.Text != DefaultRoomInstructions || initial.Revision != 1 || initial.AuthorRole != "system" || initial.AuthorMemberID != "" || !initial.UpdatedAt.Equal(testEpoch) {
		t.Fatalf("default=%+v err=%v", initial, err)
	}
	for _, text := range []string{"Owner's policy", ""} {
		room.clock.Advance(time.Second)
		changed, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, initial.Revision, text)
		if err != nil || changed.Revision != initial.Revision+1 || changed.Text != text || changed.AuthorRole != "operator" || changed.AuthorMemberID != room.boot.Human.ID {
			t.Fatalf("edit=%+v err=%v", changed, err)
		}
		restartR8Room(t, room, Config{}, fmt.Sprintf("policy-%d", changed.Revision))
		if _, err := room.repo.BootstrapProject(room.ctx, "Owner", ""); err != nil {
			t.Fatal(err)
		}
		reopened, err := room.repo.RoomInstructions(room.ctx)
		if err != nil || reopened != changed {
			t.Fatalf("reopen replaced edit/clear: %+v, %v; want %+v", reopened, err, changed)
		}
		initial = reopened
	}
	events, err := room.repo.ListPublicEvents(room.ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var revisions []int64
	for _, event := range events.Events {
		if event.EventType == "room.instructions.updated" {
			if event.ResourceID != testProjectID || event.ResourceType != "room" || event.ActorRole != "operator" || event.ActorMemberID != room.boot.Human.ID || event.ResourceRevision == nil {
				t.Fatalf("event=%+v", event)
			}
			revisions = append(revisions, *event.ResourceRevision)
		}
	}
	if len(revisions) != 2 || revisions[0] != 2 || revisions[1] != 3 {
		t.Fatalf("edit events=%v", revisions)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries", 0)
}

func TestRoomInstructionsCASValidationAuthorityAndAtomicity(t *testing.T) {
	room := newRoomFixture(t)
	worker := mustAttachAgent(t, room, "policy-worker")
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, ActorFromSession(worker.Issued.Session), 1, "agent edit"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker edit=%v", err)
	}
	for _, value := range []struct {
		rev  int64
		text string
	}{{-1, "x"}, {math.MaxInt64, "x"}, {1, " \n\t"}, {1, string([]byte{0xff})}, {1, strings.Repeat("x", MaxRoomInstructionBytes+1)}} {
		if _, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, value.rev, value.text); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("invalid revision/text: %v", err)
		}
	}
	const contenders = 12
	outcomes := make(chan error, contenders)
	var group sync.WaitGroup
	for i := 0; i < contenders; i++ {
		group.Add(1)
		go func(i int) {
			defer group.Done()
			_, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, 1, fmt.Sprintf("winner-%d", i))
			outcomes <- err
		}(i)
	}
	group.Wait()
	close(outcomes)
	winners := 0
	for err := range outcomes {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrStaleRevision) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatalf("CAS winners=%d", winners)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='room.instructions.updated'", 1)
	current, err := room.repo.RoomInstructions(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A failed event write must roll back the policy write as well.
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_policy_event BEFORE INSERT ON durable_events WHEN NEW.event_type='room.instructions.updated' BEGIN SELECT RAISE(ABORT, 'policy event failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, current.Revision, "must roll back"); err == nil {
		t.Fatal("event failure accepted")
	}
	after, err := room.repo.RoomInstructions(room.ctx)
	if err != nil || after != current {
		t.Fatalf("non-atomic policy/event: %+v %v", after, err)
	}
	if _, err := room.repo.CloseSession(room.ctx, room.operator.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, current.Revision, "closed operator"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("closed session edit=%v", err)
	}
}

func TestCoordinatorRoomInstructions(t *testing.T) {
	room := newRoomFixture(t)
	coordinator := mustAttachAgent(t, room, "policy-coordinator")
	if _, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID, coordinator.Member.Revision, ProfileCoordinator); err != nil {
		t.Fatal(err)
	}
	actor := ActorFromSession(coordinator.Issued.Session)
	policy, err := room.repo.UpdateRoomInstructions(room.ctx, actor, 1, "Coordinator policy")
	if err != nil || policy.Revision != 2 || policy.AuthorRole != "agent" || policy.AuthorMemberID != coordinator.Member.ID {
		t.Fatalf("coordinator edit = %+v, %v", policy, err)
	}
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, actor, 1, "stale"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale coordinator edit = %v", err)
	}
	member, err := room.repo.GetMember(room.ctx, coordinator.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SetAgentProfile(room.ctx, room.actor, member.ID, member.Revision, ProfileWorker); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, actor, 2, "demoted"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("demoted coordinator edit = %v", err)
	}
}

func TestRoomInstructionsUninitializedIsNotReseeded(t *testing.T) {
	room := newRoomFixture(t)
	// Represents a room bootstrapped before this new entity existed; migration
	// coverage separately proves that upgrading the schema does not insert it.
	if _, err := room.store.DB().Exec("DELETE FROM room_instructions"); err != nil {
		t.Fatal(err)
	}
	restartR8Room(t, room, Config{}, "policy-uninitialized")
	if _, err := room.repo.BootstrapProject(room.ctx, "Owner", ""); err != nil {
		t.Fatal(err)
	}
	current, err := room.repo.RoomInstructions(room.ctx)
	if err != nil || current.Revision != 0 || current.Text != "" || current.AuthorRole != "" || !current.UpdatedAt.IsZero() {
		t.Fatalf("uninitialized=%+v %v", current, err)
	}
	if _, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, 1, "stale"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("initial CAS=%v", err)
	}
	created, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, 0, "")
	if err != nil || created.Revision != 1 || created.AuthorRole != "operator" || created.Text != "" {
		t.Fatalf("explicit first clear=%+v %v", created, err)
	}
}

func TestRoomInstructionsJoinRetryUsesCurrentContext(t *testing.T) {
	room := newRoomFixture(t)
	request := testJoin("policy-join", "same-key")
	joined := mustEnroll(t, room, request)
	if joined.RoomInstructions == nil || joined.RoomInstructions.Revision != 1 {
		t.Fatalf("join=%+v", joined)
	}
	changed, err := room.repo.UpdateRoomInstructions(room.ctx, room.actor, 1, "Changed between join and retry")
	if err != nil {
		t.Fatal(err)
	}
	replay := mustEnroll(t, room, request)
	if !replay.Replayed || replay.Member.ID != joined.Member.ID || replay.EnrollmentRevision != joined.EnrollmentRevision || replay.RoomInstructions == nil || *replay.RoomInstructions != changed {
		t.Fatalf("current join retry=%+v", replay)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='member.enrolled'", 1)
	attached, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("policy-join"))
	if err != nil || attached.RoomInstructions != changed {
		t.Fatalf("reattach=%+v %v", attached.RoomInstructions, err)
	}
	snapshot, err := room.repo.ReadDurableSnapshot(room.ctx)
	if err != nil || snapshot.RoomInstructions != changed {
		t.Fatalf("snapshot=%+v %v", snapshot.RoomInstructions, err)
	}
	if _, err := dismissMember(room, room.actor, joined.Member.ID); err != nil {
		t.Fatal(err)
	}
	dismissed := mustEnroll(t, room, request)
	if dismissed.Outcome != JoinDismissed || dismissed.RoomInstructions != nil {
		t.Fatalf("dismissed replay=%+v", dismissed)
	}
	refused := mustEnroll(t, room, testJoin("policy-join", "new-key"))
	if refused.Outcome != JoinRefusedDismissed || refused.RoomInstructions != nil {
		t.Fatalf("refused join=%+v", refused)
	}
	if _, err := room.repo.UpdateRoomSettings(room.ctx, room.actor, 1, true); err != nil {
		t.Fatal(err)
	}
	if replay := mustEnroll(t, room, testJoin("policy-join", "new-key")); replay.Outcome != JoinRefusedDismissed || replay.RoomInstructions != nil {
		t.Fatalf("refusal resurrected=%+v", replay)
	}
}

func TestRoomInstructionsManagedBootstrapAndRefusedJoin(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	request := testAgentRequest("policy-managed")
	claim, err := claimRegistered(t, room, manager, ManagedControlClaimRequest{Subject: request.Subject, DisplayName: request.DisplayName, BindingID: "policy-binding", AcquisitionID: "policy-acquisition"})
	if err != nil {
		t.Fatal(err)
	}
	owner := manager
	owner.BindingID, owner.AcquisitionID, owner.OwnershipRevision = claim.Owner.BindingID, claim.Owner.AcquisitionID, claim.Owner.Revision
	owner.EffectAuthority = claim.Owner.EffectAuthority
	request.ManagedOwner = &owner
	attached, err := room.repo.IssueAgentSession(room.ctx, request)
	if err != nil || attached.RoomInstructions.Revision != 1 || attached.RoomInstructions.Text != DefaultRoomInstructions {
		t.Fatalf("managed bootstrap=%+v %v", attached.RoomInstructions, err)
	}
	refused := mustEnroll(t, room, testJoin("policy-managed", "managed-key"))
	if refused.Outcome != JoinManagedOwned || refused.RoomInstructions != nil {
		t.Fatalf("managed join=%+v", refused)
	}
	if replay := mustEnroll(t, room, testJoin("policy-managed", "managed-key")); replay.Outcome != JoinManagedOwned || !replay.Replayed || replay.RoomInstructions != nil {
		t.Fatalf("managed replay=%+v", replay)
	}
}
