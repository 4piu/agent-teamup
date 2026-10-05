package chat

import (
	"errors"
	"sync"
	"testing"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

func testJoin(subject, key string) JoinRequest {
	request := testAgentRequest(subject)
	return JoinRequest{
		Subject: request.Subject, DisplayName: request.DisplayName, Description: request.Description,
		AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, IdempotencyKey: key,
	}
}

func mustEnroll(t *testing.T, room *roomFixture, request JoinRequest) JoinResult {
	t.Helper()
	result, err := room.repo.EnrollAgent(room.ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestReattachNeverCreatesOrRestores(t *testing.T) {
	room := newRoomFixture(t)
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("unknown")); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("unknown subject reattach = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members", 0)

	member, _, err := room.repo.FindOrCreateAgent(room.ctx, testAgentRequest("never-joined").Subject, "Never joined", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("never-joined")); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("active but never enrolled reattach = %v", err)
	}

	mustEnroll(t, room, testJoin("dismissed", "join-1"))
	attached, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("dismissed"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, attached.Member.ID); err != nil {
		t.Fatal(err)
	}
	restoredBefore := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.restored'")
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("dismissed")); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("dismissed reattach = %v", err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.restored'"); got != restoredBefore {
		t.Fatal("reattach emitted member.restored")
	}
	current, err := room.repo.GetMember(room.ctx, attached.Member.ID)
	if err != nil || current.Membership != MemberDismissed {
		t.Fatalf("reattach changed dismissed member %#v %v", current, err)
	}
	_ = member
}

func TestReattachRefusesSecondSessionAndLeavesItUntouched(t *testing.T) {
	room := newRoomFixture(t)
	mustEnroll(t, room, testJoin("single", "join-1"))
	first, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("single"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("single")); !errors.Is(err, ErrMemberAlreadyOnline) {
		t.Fatalf("second reattach = %v", err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, first.Issued.Handle); err != nil {
		t.Fatalf("live session disturbed: %v", err)
	}
}

func TestManagedLifecycleKeepsOptInSeparate(t *testing.T) {
	t.Run("managed then released is not enrolled", func(t *testing.T) {
		room := newRoomFixture(t)
		manager := installManagedServiceFixture(t, room)
		subject := AgentSubject{Namespace: "fixture/local", Value: "managed-only"}
		claim, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "b", AcquisitionID: "a"})
		if err != nil {
			t.Fatal(err)
		}
		request := AgentSessionRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1"}
		if _, err := room.repo.ReattachAgentSession(room.ctx, request); !errors.Is(err, ErrManagedOwned) {
			t.Fatalf("managed reattach = %v", err)
		}
		if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: claim.MemberID, Owner: *claim.Owner}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.ReattachAgentSession(room.ctx, request); !errors.Is(err, ErrNotEnrolled) {
			t.Fatalf("released managed-only member reattached: %v", err)
		}
	})
	t.Run("joined then managed then released keeps opt-in", func(t *testing.T) {
		room := newRoomFixture(t)
		manager := installManagedServiceFixture(t, room)
		subject := AgentSubject{Namespace: "fixture/local", Value: "joined-first"}
		join := JoinRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "join-1"}
		mustEnroll(t, room, join)
		claim, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "b", AcquisitionID: "a"})
		if err != nil {
			t.Fatal(err)
		}
		request := AgentSessionRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1"}
		if _, err := room.repo.ReattachAgentSession(room.ctx, request); !errors.Is(err, ErrManagedOwned) {
			t.Fatalf("managed reattach = %v", err)
		}
		if replay := mustEnroll(t, room, join); replay.Outcome != JoinManagedOwned || !replay.Replayed {
			t.Fatalf("applied intent replay under managed control = %#v", replay)
		}
		if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: claim.MemberID, Owner: *claim.Owner}); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.ReattachAgentSession(room.ctx, request); err != nil {
			t.Fatalf("joined member lost opt-in through managed control: %v", err)
		}
	})
	t.Run("join of a managed member is refused and stays refused", func(t *testing.T) {
		room := newRoomFixture(t)
		manager := installManagedServiceFixture(t, room)
		subject := AgentSubject{Namespace: "fixture/local", Value: "managed-join"}
		claim, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "b", AcquisitionID: "a"})
		if err != nil {
			t.Fatal(err)
		}
		join := JoinRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "join-1"}
		if refused := mustEnroll(t, room, join); refused.Outcome != JoinManagedOwned || refused.Replayed {
			t.Fatalf("managed join = %#v", refused)
		}
		if _, err := room.repo.ReleaseManagedControl(room.ctx, manager, ManagedControlReleaseRequest{MemberID: claim.MemberID, Owner: *claim.Owner}); err != nil {
			t.Fatal(err)
		}
		if replay := mustEnroll(t, room, join); replay.Outcome != JoinManagedOwned || !replay.Replayed {
			t.Fatalf("refused intent was re-applied after release = %#v", replay)
		}
		request := AgentSessionRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1"}
		if _, err := room.repo.ReattachAgentSession(room.ctx, request); !errors.Is(err, ErrNotEnrolled) {
			t.Fatalf("refused join enrolled the member: %v", err)
		}
		join.IdempotencyKey = "join-2"
		if fresh := mustEnroll(t, room, join); fresh.Outcome != JoinEnrolled {
			t.Fatalf("new intent after release = %#v", fresh)
		}
	})
}

func TestJoinIntentReplayAndConcurrency(t *testing.T) {
	room := newRoomFixture(t)
	join := testJoin("concurrent", "join-1")
	var wg sync.WaitGroup
	results := make([]JoinResult, 8)
	errs := make([]error, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = room.repo.EnrollAgent(room.ctx, join)
		}(i)
	}
	wg.Wait()
	replays := 0
	for i := range results {
		if errs[i] != nil || results[i].Outcome != JoinEnrolled || results[i].Member.ID != results[0].Member.ID {
			t.Fatalf("join %d = %#v %v", i, results[i], errs[i])
		}
		if results[i].Replayed {
			replays++
		}
	}
	if replays != len(results)-1 {
		t.Fatalf("replays = %d, want %d", replays, len(results)-1)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.created'", 2) // human + agent

	conflicting := join
	conflicting.DisplayName = "Someone else"
	if _, err := room.repo.EnrollAgent(room.ctx, conflicting); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key, different payload = %v", err)
	}
	conflicting = join
	conflicting.AdapterVersion = "2"
	if _, err := room.repo.EnrollAgent(room.ctx, conflicting); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key, different adapter version = %v", err)
	}
}

func TestJoinReplayAfterDismissalNeverRestores(t *testing.T) {
	room := newRoomFixture(t)
	j1 := testJoin("replay", "j1")
	first := mustEnroll(t, room, j1)
	if _, err := room.repo.DismissMember(room.ctx, room.actor, first.Member.ID); err != nil {
		t.Fatal(err)
	}
	replay := mustEnroll(t, room, j1)
	if replay.Outcome != JoinDismissedSinceJoin || !replay.Replayed || replay.Member.Membership != MemberDismissed {
		t.Fatalf("J1 replay after dismissal = %#v", replay)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.restored'"); got != 0 {
		t.Fatalf("J1 replay restored the member (%d events)", got)
	}

	// The same replay after a server restart: intent records are durable.
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenWithOptions(testProjectID, room.path, storage.Options{Now: room.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sessions, err := session.NewManager("instance-b", session.Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	repo, err := New(room.ctx, store, sessions, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	room.store, room.sessions, room.repo = store, sessions, repo
	if again := mustEnroll(t, room, j1); again.Outcome != JoinDismissedSinceJoin || !again.Replayed {
		t.Fatalf("J1 replay after restart = %#v", again)
	}

	j2 := testJoin("replay", "j2")
	restored := mustEnroll(t, room, j2)
	if restored.Outcome != JoinEnrolled || restored.Replayed || restored.Member.Membership != MemberActive || restored.Member.ID != first.Member.ID {
		t.Fatalf("J2 = %#v", restored)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.restored'"); got != 1 {
		t.Fatalf("J2 restored events = %d", got)
	}
	if late := mustEnroll(t, room, j1); late.Outcome != JoinEnrolled || !late.Replayed {
		t.Fatalf("J1 replay after J2 = %#v", late)
	}
	if late := mustEnroll(t, room, j1); late.EnrollmentRevision != restored.EnrollmentRevision {
		t.Fatalf("replay changed the enrollment revision: %d != %d", late.EnrollmentRevision, restored.EnrollmentRevision)
	}
}

func TestJoinReportsStateAfterSetupRaces(t *testing.T) {
	t.Run("dismissal between enrollment and setup", func(t *testing.T) {
		room := newRoomFixture(t)
		join := testJoin("race-dismiss", "j1")
		joined := mustEnroll(t, room, join)
		if _, err := room.repo.DismissMember(room.ctx, room.actor, joined.Member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("race-dismiss")); !errors.Is(err, ErrMemberDismissed) {
			t.Fatalf("setup after dismissal = %v", err)
		}
		if state := mustEnroll(t, room, join); state.Outcome != JoinDismissedSinceJoin {
			t.Fatalf("reported state = %#v", state)
		}
	})
	t.Run("managed claim between enrollment and setup", func(t *testing.T) {
		room := newRoomFixture(t)
		manager := installManagedServiceFixture(t, room)
		subject := AgentSubject{Namespace: "fixture/local", Value: "race-managed"}
		join := JoinRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "j1"}
		mustEnroll(t, room, join)
		if _, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "b", AcquisitionID: "a"}); err != nil {
			t.Fatal(err)
		}
		request := AgentSessionRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1"}
		if _, err := room.repo.ReattachAgentSession(room.ctx, request); !errors.Is(err, ErrManagedOwned) {
			t.Fatalf("setup after managed claim = %v", err)
		}
		if state := mustEnroll(t, room, join); state.Outcome != JoinManagedOwned {
			t.Fatalf("reported state = %#v", state)
		}
	})
}

func TestEnrollmentRevisionTransitions(t *testing.T) {
	room := newRoomFixture(t)
	joined := mustEnroll(t, room, testJoin("revisions", "j1"))
	if joined.EnrollmentRevision != 1 {
		t.Fatalf("join revision = %d", joined.EnrollmentRevision)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, joined.Member.ID); err != nil {
		t.Fatal(err)
	}
	restored, err := room.repo.RestoreMember(room.ctx, room.actor, joined.Member.ID)
	if err != nil || restored.Membership != MemberActive {
		t.Fatalf("restore %#v %v", restored, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT byoc_enrollment_revision FROM agent_members WHERE member_id = ?", 3, joined.Member.ID)
	// Operator restore revives the earlier opt-in.
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("revisions")); err != nil {
		t.Fatalf("reattach after operator restore = %v", err)
	}

	// Operator restore never invents opt-in.
	plain, _, err := room.repo.FindOrCreateAgent(room.ctx, testAgentRequest("never-opted").Subject, "Plain", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, plain.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.RestoreMember(room.ctx, room.actor, plain.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("never-opted")); !errors.Is(err, ErrNotEnrolled) {
		t.Fatalf("operator restore invented opt-in: %v", err)
	}
}

func TestIssueAgentSessionIsManagedOnly(t *testing.T) {
	room := newRoomFixture(t)
	if _, err := room.repo.IssueAgentSession(room.ctx, testAgentRequest("byoc")); !errors.Is(err, ErrInvariant) {
		t.Fatalf("BYOC IssueAgentSession = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members", 0)
}

func TestRefusedJoinReportsCurrentRevisionAndChangesNothing(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	subject := AgentSubject{Namespace: "fixture/local", Value: "joined-then-claimed"}
	join := JoinRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "j1"}
	joined := mustEnroll(t, room, join)
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "b", AcquisitionID: "a"}); err != nil {
		t.Fatal(err)
	}
	var enrolledBefore int64
	if err := room.store.DB().QueryRow("SELECT byoc_enrolled_at_us FROM agent_members WHERE member_id = ?", joined.Member.ID).Scan(&enrolledBefore); err != nil {
		t.Fatal(err)
	}
	join.IdempotencyKey = "j2"
	refused := mustEnroll(t, room, join)
	if refused.Outcome != JoinManagedOwned || refused.Replayed || refused.EnrollmentRevision != joined.EnrollmentRevision {
		t.Fatalf("fresh refusal = %#v, want revision %d", refused, joined.EnrollmentRevision)
	}
	replay := mustEnroll(t, room, join)
	if replay.Outcome != JoinManagedOwned || !replay.Replayed || replay.EnrollmentRevision != joined.EnrollmentRevision {
		t.Fatalf("refusal replay = %#v, want revision %d", replay, joined.EnrollmentRevision)
	}
	var enrolledAfter, revisionAfter int64
	if err := room.store.DB().QueryRow("SELECT byoc_enrolled_at_us, byoc_enrollment_revision FROM agent_members WHERE member_id = ?", joined.Member.ID).Scan(&enrolledAfter, &revisionAfter); err != nil {
		t.Fatal(err)
	}
	if enrolledAfter != enrolledBefore || revisionAfter != joined.EnrollmentRevision {
		t.Fatalf("refusal changed opt-in: at %d→%d revision %d→%d", enrolledBefore, enrolledAfter, joined.EnrollmentRevision, revisionAfter)
	}
	assertCountArgs(t, room.store.DB(), "SELECT enrollment_revision FROM agent_join_intents WHERE idempotency_key = ?", int(joined.EnrollmentRevision), "j2")
}

func TestMemberEnrolledEventOncePerAppliedIntent(t *testing.T) {
	room := newRoomFixture(t)
	manager := installManagedServiceFixture(t, room)
	countEnrolled := func() int {
		return queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.enrolled'")
	}
	// An existing active member that never opted in becomes enrolled.
	existing, _, err := room.repo.FindOrCreateAgent(room.ctx, testAgentRequest("existing").Subject, "Existing", "")
	if err != nil {
		t.Fatal(err)
	}
	joined := mustEnroll(t, room, testJoin("existing", "j1"))
	if joined.Member.ID != existing.ID || countEnrolled() != 1 {
		t.Fatalf("existing-member join = %#v, events %d", joined, countEnrolled())
	}
	mustEnroll(t, room, testJoin("existing", "j1"))
	if countEnrolled() != 1 {
		t.Fatal("replay emitted member.enrolled")
	}
	subject := AgentSubject{Namespace: "fixture/local", Value: "managed"}
	if _, err := room.repo.ClaimManagedControl(room.ctx, manager, ManagedControlClaimRequest{Subject: subject, DisplayName: "Owned", BindingID: "b", AcquisitionID: "a"}); err != nil {
		t.Fatal(err)
	}
	mustEnroll(t, room, JoinRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "j1"})
	if countEnrolled() != 1 {
		t.Fatal("refusal emitted member.enrolled")
	}

	page, err := room.repo.ListPublicEvents(room.ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, event := range page.Events {
		if event.EventType != "member.enrolled" {
			continue
		}
		found++
		if event.ResourceType != "member" || event.ResourceID != existing.ID || event.ResourceRevision == nil || *event.ResourceRevision != joined.Member.Revision || event.ActorRole != "system" {
			t.Fatalf("public member.enrolled = %#v", event)
		}
	}
	if found != 1 {
		t.Fatalf("public member.enrolled events = %d", found)
	}
}
