package chat

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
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
	if _, err := dismissMember(room, room.actor, attached.Member.ID); err != nil {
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

func TestReattachReplacesSecondSession(t *testing.T) {
	room := newRoomFixture(t)
	mustEnroll(t, room, testJoin("single", "join-1"))
	first, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("single"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("single"))
	if err != nil {
		t.Fatalf("second reattach = %v", err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, first.Issued.Handle); !errors.Is(err, session.ErrSessionReplaced) {
		t.Fatalf("old session = %v", err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, second.Issued.Handle); err != nil {
		t.Fatalf("new session = %v", err)
	}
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

// enableDismissedRejoin turns the room's rejoin setting on.
func enableDismissedRejoin(t *testing.T, room *roomFixture) {
	t.Helper()
	room.repo.SetAllowDismissedRejoin(true)
}

func TestJoinAfterDismissalNeverRevives(t *testing.T) {
	room := newRoomFixture(t)
	j1 := testJoin("replay", "j1")
	first := mustEnroll(t, room, j1)
	if _, err := dismissMember(room, room.actor, first.Member.ID); err != nil {
		t.Fatal(err)
	}
	replay := mustEnroll(t, room, j1)
	if replay.Outcome != JoinDismissed || !replay.Replayed || replay.Member.Membership != MemberDismissed {
		t.Fatalf("J1 replay after dismissal = %#v", replay)
	}

	// Rejoin off: a new key is refused, and the refusal is kept for that key.
	j2 := testJoin("replay", "j2")
	if refused := mustEnroll(t, room, j2); refused.Outcome != JoinRefusedDismissed || refused.Replayed || refused.Member.ID != "" {
		t.Fatalf("J2 = %#v", refused)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM agent_join_intents WHERE idempotency_key = 'j2' AND outcome = 'refused_dismissed' AND member_id IS NULL", 1)

	// Rejoin on: J2 stays refused (its outcome is bound to the key); a new key
	// J3 creates a new member that inherits nothing.
	enableDismissedRejoin(t, room)
	if replayed := mustEnroll(t, room, j2); replayed.Outcome != JoinRefusedDismissed || !replayed.Replayed {
		t.Fatalf("J2 replay after enabling rejoin = %#v", replayed)
	}
	replacement := mustEnroll(t, room, testJoin("replay", "j3"))
	if replacement.Outcome != JoinEnrolled || replacement.Replayed || replacement.Member.ID == first.Member.ID ||
		replacement.Member.Membership != MemberActive || replacement.EnrollmentRevision != 1 {
		t.Fatalf("J3 = %#v", replacement)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM members WHERE member_id = ? AND authority_epoch = 1", 1, replacement.Member.ID)
	if late := mustEnroll(t, room, j1); late.Outcome != JoinDismissed || late.Member.ID != first.Member.ID {
		t.Fatalf("J1 replay after J3 = %#v", late)
	}

	// Turning rejoin off again leaves the admitted replacement untouched.
	room.repo.SetAllowDismissedRejoin(false)
	if current, err := room.repo.GetMember(room.ctx, replacement.Member.ID); err != nil || current.Membership != MemberActive {
		t.Fatalf("replacement after disabling rejoin = %#v, %v", current, err)
	}
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("replay")); err != nil {
		t.Fatalf("replacement reattach after disabling rejoin = %v", err)
	}
	if got := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'member.restored'"); got != 0 {
		t.Fatalf("a member was restored (%d events)", got)
	}

	// The same replays after a server restart: intent records are durable.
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
	if again := mustEnroll(t, room, j1); again.Outcome != JoinDismissed || !again.Replayed {
		t.Fatalf("J1 replay after restart = %#v", again)
	}
	if again := mustEnroll(t, room, j2); again.Outcome != JoinRefusedDismissed || !again.Replayed {
		t.Fatalf("J2 replay after restart = %#v", again)
	}
}

func TestJoinReportsStateAfterSetupRaces(t *testing.T) {
	t.Run("dismissal between enrollment and setup", func(t *testing.T) {
		room := newRoomFixture(t)
		join := testJoin("race-dismiss", "j1")
		joined := mustEnroll(t, room, join)
		if _, err := dismissMember(room, room.actor, joined.Member.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("race-dismiss")); !errors.Is(err, ErrMemberDismissed) {
			t.Fatalf("setup after dismissal = %v", err)
		}
		if state := mustEnroll(t, room, join); state.Outcome != JoinDismissed {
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
	if _, err := dismissMember(room, room.actor, joined.Member.ID); err != nil {
		t.Fatal(err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT byoc_enrollment_revision FROM agent_members WHERE member_id = ?", 2, joined.Member.ID)
	// Dismissal is final: nothing revives the member or its opt-in.
	if _, err := room.repo.ReattachAgentSession(room.ctx, testAgentRequest("revisions")); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("reattach after dismissal = %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM agent_members WHERE member_id = ? AND retired_at_us IS NOT NULL", 1, joined.Member.ID)
	assertCountArgs(t, room.store.DB(), "SELECT authority_epoch FROM members WHERE member_id = ?", 2, joined.Member.ID)
}

func TestMemberEnrolledEventOncePerAppliedIntent(t *testing.T) {
	room := newRoomFixture(t)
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
	admitTestManaged(t, room, subject, "Owned")
	joinedManaged := mustEnroll(t, room, JoinRequest{Subject: subject, DisplayName: "Owned", AdapterID: "fixture", AdapterVersion: "1", IdempotencyKey: "j1"})
	if joinedManaged.Outcome != JoinManagedOwned || countEnrolled() != 1 {
		t.Fatalf("managed join = %+v, enrolled events=%d", joinedManaged, countEnrolled())
	}

	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{}, 0, 100)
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

// TestNoRestoreVocabularyRemainsInCore pins the removal of restore, revive and
// dismissed_since_join from the core, the Web UI and every connector surface.
func TestNoRestoreVocabularyRemainsInCore(t *testing.T) {
	forbidden := regexp.MustCompile(`RestoreMember|member\.restored|dismissed_since_join|JoinDismissedSinceJoin|restores this member`)
	for _, dir := range []string{"../chat", "../httpapi", "../storage", "../cli", "../../protocol", "../../plugins/webui/frontend/src", "../../plugins/webui/assets",
		"../connectors", "../../opencodebootstrap", "../../conformance/fixture-connector",
		"../../plugins/session-manager/internal/copilotadapter"} {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if strings.HasSuffix(path, "_test.go") || strings.Contains(path, ".test.") ||
				!(strings.HasSuffix(path, ".go") || strings.HasSuffix(path, ".json") || strings.HasSuffix(path, ".sql") ||
					strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".tsx") || strings.HasSuffix(path, ".js")) {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if match := forbidden.Find(data); match != nil {
				t.Errorf("%s still contains %q", path, match)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
