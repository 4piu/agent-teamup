package chat

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
	"github.com/4piu/agent-teamup/internal/storage"
)

const testProjectID = "prj_00000000000000000000000000"

var testEpoch = time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (clock *testClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *testClock) Advance(duration time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(duration)
}

type roomFixture struct {
	ctx      context.Context
	path     string
	store    *storage.Store
	sessions *session.Manager
	repo     *Repository
	clock    *testClock
	boot     BootstrapResult
	operator session.Issued
	actor    Actor
	// files holds the instruction bodies, as the configuration folder would.
	files *memoryInstructions
}

// testDefaultRoomInstructions is the policy text fixtures seed so tests of
// instruction behaviour start from a room that has one.
const testDefaultRoomInstructions = `A message can wake each agent you address and cost that agent a model turn. So:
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

func newRoomFixture(t *testing.T) *roomFixture {
	return newRoomFixtureWithConfig(t, Config{})
}

func newRoomFixtureWithConfig(t *testing.T, config Config) *roomFixture {
	return newRoomFixtureWithSessions(t, config, session.Config{})
}

// newRoomFixtureWithSessions also sets the session lease, for tests that move
// the fake clock further than the default lease.
func newRoomFixtureWithSessions(t *testing.T, config Config, sessionConfig session.Config) *roomFixture {
	t.Helper()
	ctx := context.Background()
	clock := &testClock{now: testEpoch}
	path := filepath.Join(t.TempDir(), "state", "room.sqlite3")
	store, err := storage.OpenWithOptions(testProjectID, path, storage.Options{Now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sessionConfig.Clock = clock
	sessions, err := session.NewManager("instance-a", sessionConfig)
	if err != nil {
		t.Fatal(err)
	}
	config.Clock = clock
	files := newMemoryInstructions()
	if config.Instructions == nil {
		config.Instructions = files
	}
	repo, err := New(ctx, store, sessions, config)
	if err != nil {
		t.Fatal(err)
	}
	boot, err := repo.BootstrapProject(ctx, "Owner", "human boss")
	if err != nil {
		t.Fatal(err)
	}
	if err := files.Write(RoomInstructionFile, testDefaultRoomInstructions); err != nil {
		t.Fatal(err)
	}
	if err := repo.SyncInstructions(ctx); err != nil {
		t.Fatal(err)
	}
	operator, err := repo.IssueOperatorSession(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	return &roomFixture{
		ctx: ctx, path: path, store: store, sessions: sessions, repo: repo,
		clock: clock, boot: boot, operator: operator, actor: ActorFromSession(operator.Session), files: files,
	}
}

func TestProjectBootstrapIsAtomicAndIdempotent(t *testing.T) {
	room := newRoomFixture(t)
	again, err := room.repo.BootstrapProject(room.ctx, "Ignored replacement", "ignored")
	if err != nil {
		t.Fatal(err)
	}
	if again.Human.ID != room.boot.Human.ID || again.Human.DisplayName != "Owner" {
		t.Fatalf("bootstrap replaced human: %#v", again.Human)
	}
	if again.Global.ID != room.boot.Global.ID || !again.Global.Global || again.Global.Name != "global" {
		t.Fatalf("bootstrap replaced global: %#v", again.Global)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM members WHERE kind = 'human'", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM channels WHERE is_global = 1", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type IN ('member.created','channel.created')", 2)
}

func TestConcurrentAgentFindOrCreateUsesOneSubjectAndGlobalCohort(t *testing.T) {
	room := newRoomFixture(t)
	subject := AgentSubject{Namespace: "fixture/local", Value: "conversation-1"}
	const workers = 24
	ids := make(chan string, workers)
	errs := make(chan error, workers)
	var wait sync.WaitGroup
	for index := 0; index < workers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			member, _, err := room.repo.FindOrCreateAgent(room.ctx, subject, "Worker", "engineer")
			if err != nil {
				errs <- err
				return
			}
			ids <- member.ID
		}()
	}
	wait.Wait()
	close(ids)
	close(errs)
	for err := range errs {
		t.Errorf("FindOrCreateAgent: %v", err)
	}
	var first string
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatalf("connector subject created multiple members: %q, %q", first, id)
		}
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members", 1)
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM channel_cohort_members
WHERE member_id = ? AND channel_id = ?`, 1, first, room.boot.Global.ID)

	member, created, err := room.repo.FindOrCreateAgent(room.ctx, subject, "Silently changed", "changed")
	if err != nil || created {
		t.Fatalf("reuse = %#v, created=%v, err=%v", member, created, err)
	}
	if member.DisplayName != "Worker" || member.Description != "engineer" {
		t.Fatalf("reuse silently rewrote current metadata: %#v", member)
	}
}

func TestNativeConversationIdentitySurvivesAdapterChange(t *testing.T) {
	room := newRoomFixture(t)
	byoc := testAgentRequest("same-native-conversation")
	byoc.Subject.Namespace = "codex"
	byoc.AdapterID = "teamup.codex"
	first, err := room.attachAgent(byoc)
	if err != nil {
		t.Fatal(err)
	}

	managed := byoc
	managed.AdapterID = "codex-app-server"
	second, err := room.attachAgent(managed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, first.Issued.Handle); !errors.Is(err, session.ErrSessionReplaced) {
		t.Fatalf("replaced controller heartbeat = %v", err)
	}
	if second.Member.ID != first.Member.ID || second.Issued.Session.ID == first.Issued.Session.ID {
		t.Fatalf("adapter change split the native conversation: first=%s second=%s", first.Member.ID, second.Member.ID)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM agent_members", 1)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channel_cohort_members WHERE member_id = ?", 1, first.Member.ID)
	if _, err := room.repo.CloseSession(room.ctx, second.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	returned, err := room.attachAgent(byoc)
	if err != nil {
		t.Fatal(err)
	}
	if returned.Member.ID != first.Member.ID {
		t.Fatalf("return to BYOC split the native conversation: first=%s returned=%s", first.Member.ID, returned.Member.ID)
	}

	otherHarness := testAgentRequest("same-native-conversation")
	otherHarness.Subject.Namespace = "other-harness"
	other, err := room.attachAgent(otherHarness)
	if err != nil {
		t.Fatal(err)
	}
	if other.Member.ID == first.Member.ID {
		t.Fatal("another harness reused the Codex member for a colliding native ID")
	}
}

func TestLogicalSessionFenceHeartbeatDetachCloseAndExpiry(t *testing.T) {
	room := newRoomFixture(t)
	request := testAgentRequest("session-flow")
	attached, err := room.attachAgent(request)
	if err != nil {
		t.Fatal(err)
	}
	if !attached.Member.Online || attached.Member.CurrentSessionID != attached.Issued.Session.ID {
		t.Fatalf("agent not fenced online: %#v", attached.Member)
	}
	if len(attached.ChannelIDs) != 1 || attached.ChannelIDs[0] != room.boot.Global.ID {
		t.Fatalf("default onboarding channels = %v", attached.ChannelIDs)
	}
	replacement, err := room.attachAgent(request)
	if err != nil {
		t.Fatalf("replacement attach = %v", err)
	}
	if _, err := room.repo.Heartbeat(room.ctx, attached.Issued.Handle); !errors.Is(err, session.ErrSessionReplaced) {
		t.Fatalf("old handle = %v", err)
	}
	attached = replacement

	room.clock.Advance(30 * time.Second)
	heartbeat, err := room.repo.Heartbeat(room.ctx, attached.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	var durableExpiry int64
	if err := room.store.DB().QueryRow("SELECT expires_at_us FROM logical_sessions WHERE session_id = ?", heartbeat.ID).Scan(&durableExpiry); err != nil {
		t.Fatal(err)
	}
	if durableExpiry != heartbeat.ExpiresAt.UnixMicro() {
		t.Fatalf("durable expiry = %d, memory = %d", durableExpiry, heartbeat.ExpiresAt.UnixMicro())
	}

	detached, err := room.repo.DetachCurrentSession(room.ctx, room.actor, attached.Member.ID, attached.Member.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if detached.Online || detached.CurrentSessionID != "" || detached.Revision != attached.Member.Revision+1 {
		t.Fatalf("detached member = %#v", detached)
	}
	if _, err := room.sessions.Authenticate(attached.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("detached credential remains usable: %v", err)
	}

	second, err := room.attachAgent(request)
	if err != nil {
		t.Fatal(err)
	}
	if second.Member.ID != attached.Member.ID || second.Issued.Session.ID == attached.Issued.Session.ID {
		t.Fatal("reattach changed member or reused logical session")
	}
	closed, err := room.repo.CloseSession(room.ctx, second.Issued.Handle)
	if err != nil || closed.Status != session.StatusClosed {
		t.Fatalf("close = %#v, %v", closed, err)
	}
	afterClose, err := room.repo.GetMember(room.ctx, attached.Member.ID)
	if err != nil || afterClose.Online || afterClose.LastOnlineAt.IsZero() {
		t.Fatalf("presence after close = %#v, %v", afterClose, err)
	}

	third, err := room.attachAgent(request)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(90 * time.Second)
	reaped, err := room.repo.ReapExpiredSessions(room.ctx)
	if err != nil || len(reaped) < 1 {
		t.Fatalf("reap = %d, %v", len(reaped), err)
	}
	afterExpiry, err := room.repo.GetMember(room.ctx, third.Member.ID)
	if err != nil || afterExpiry.Online {
		t.Fatalf("presence after expiry = %#v, %v", afterExpiry, err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "expired", third.Issued.Session.ID)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type LIKE 'session.%'", 0)
}

func TestExpiredHeartbeatPersistsTerminalFenceWithoutReaper(t *testing.T) {
	room := newRoomFixture(t)
	attached, err := room.attachAgent(testAgentRequest("heartbeat-expiry"))
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(session.DefaultLeaseDuration)
	if _, err := room.repo.Heartbeat(room.ctx, attached.Issued.Handle); !errors.Is(err, session.ErrSessionExpired) {
		t.Fatalf("expired heartbeat = %v", err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "expired", attached.Issued.Session.ID)
	member, err := room.repo.GetMember(room.ctx, attached.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if member.Online || member.CurrentSessionID != "" || member.LastOnlineAt.IsZero() {
		t.Fatalf("expired heartbeat left durable presence/fence: %#v", member)
	}
}

func TestConcurrentAgentAttachHasOneCurrentSession(t *testing.T) {
	room := newRoomFixture(t)
	request := testAgentRequest("attach-race")
	if _, _, err := room.repo.FindOrCreateAgent(room.ctx, request.Subject, request.DisplayName, request.Description); err != nil {
		t.Fatal(err)
	}
	const contenders = 20
	results := make(chan AgentAttachment, contenders)
	errs := make(chan error, contenders)
	var wait sync.WaitGroup
	for index := 0; index < contenders; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			attached, err := room.attachAgent(request)
			if err != nil {
				errs <- err
				return
			}
			results <- attached
		}()
	}
	wait.Wait()
	close(results)
	close(errs)
	wins := 0
	memberID := ""
	for attached := range results {
		memberID = attached.Member.ID
		wins++
	}
	if wins != contenders {
		t.Fatalf("successful attaches = %d, want %d", wins, contenders)
	}
	for err := range errs {
		t.Errorf("attach = %v", err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM logical_sessions
WHERE acting_member_id = ? AND status = 'active'`, 1, memberID)
}

func TestHumanPresenceTracksMultipleOperatorSessions(t *testing.T) {
	room := newRoomFixture(t)
	second, err := room.repo.IssueOperatorSession(room.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, room.operator.Handle); err != nil {
		t.Fatal(err)
	}
	human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || !human.Online {
		t.Fatalf("human went offline with another session: %#v, %v", human, err)
	}
	room.clock.Advance(time.Second)
	if _, err := room.repo.CloseSession(room.ctx, second.Handle); err != nil {
		t.Fatal(err)
	}
	human, err = room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || human.Online || human.LastOnlineAt != room.clock.Now() {
		t.Fatalf("human final presence = %#v, %v", human, err)
	}
}

func TestCoordinatorRoomAdministrationAndOwnerOnlyProfile(t *testing.T) {
	room := newRoomFixture(t)
	coordinator := mustAttachAgent(t, room, "coordinator")
	worker := mustAttachAgent(t, room, "worker")
	updatedWorker, err := room.repo.UpdateMemberMetadata(room.ctx, room.actor, worker.Member.ID,
		worker.Member.Revision, "Backend worker", "owns the API")
	if err != nil {
		t.Fatal(err)
	}
	if updatedWorker.DisplayName != "Backend worker" || updatedWorker.Description != "owns the API" {
		t.Fatalf("current member metadata = %#v", updatedWorker)
	}
	worker.Member = updatedWorker
	profiled, err := room.repo.SetAgentProfile(room.ctx, room.actor, coordinator.Member.ID,
		coordinator.Member.Revision, ProfileCoordinator)
	if err != nil {
		t.Fatal(err)
	}
	coordinatorActor := ActorFromSession(coordinator.Issued.Session)
	channel, err := room.repo.CreateChannel(room.ctx, coordinatorActor, "engineers-key", "engineers", "implementation")
	if err != nil {
		t.Fatal(err)
	}
	ownerChannel, err := room.repo.CreateChannel(room.ctx, room.actor, "engineers-key", "engineers", "implementation")
	if err != nil || ownerChannel.ID == channel.ID {
		t.Fatalf("actor-scoped channel create = %#v, %v", ownerChannel, err)
	}
	cohort, err := room.repo.SetChannelCohort(room.ctx, coordinatorActor, channel.ID,
		channel.Revision, []string{worker.Member.ID, coordinator.Member.ID, worker.Member.ID})
	if err != nil {
		t.Fatal(err)
	}
	wantIDs := []string{coordinator.Member.ID, worker.Member.ID}
	sort.Strings(wantIDs)
	if !equalStrings(cohort.MemberIDs, wantIDs) {
		t.Fatalf("cohort = %v, want %v", cohort.MemberIDs, wantIDs)
	}
	if _, err := room.repo.SetChannelCohort(room.ctx, coordinatorActor, room.boot.Global.ID,
		room.boot.Global.Revision, []string{worker.Member.ID}); !errors.Is(err, ErrGlobalChannel) {
		t.Fatalf("global cohort mutation = %v", err)
	}
	if _, err := room.repo.SetChannelCohort(room.ctx, coordinatorActor, channel.ID,
		cohort.Channel.Revision, []string{room.boot.Human.ID}); !errors.Is(err, ErrConflict) {
		t.Fatalf("human cohort membership = %v", err)
	}
	instruction, err := room.repo.UpdateInstruction(room.ctx, coordinatorActor, channel.ID, 0, "Review before merging.")
	if err != nil {
		t.Fatal(err)
	}
	if instruction.AuthorMemberID != coordinator.Member.ID || instruction.AuthorRole != session.RoleAgent {
		t.Fatalf("instruction attribution = %#v", instruction)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, coordinatorActor, channel.ID, instruction.Revision, "   "); err == nil {
		t.Fatal("blank instruction was accepted")
	}
	if _, err := room.repo.UpdateInstruction(
		room.ctx, coordinatorActor, channel.ID, instruction.Revision, strings.Repeat("x", maxInstructionBytes+1),
	); err == nil {
		t.Fatal("oversized instruction was accepted")
	}
	if _, err := room.repo.SetAgentProfile(room.ctx, coordinatorActor, worker.Member.ID,
		worker.Member.Revision, ProfileCoordinator); !errors.Is(err, ErrForbidden) {
		t.Fatalf("coordinator assigned coordinator: %v", err)
	}
	workerActor := ActorFromSession(worker.Issued.Session)
	if _, err := room.repo.CreateChannel(room.ctx, workerActor, "forbidden-key", "forbidden", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker administered room: %v", err)
	}

	dismissed, err := dismissMember(room, coordinatorActor, worker.Member.ID)
	if err != nil || dismissed.Member.Membership != MemberDismissed {
		t.Fatalf("coordinator dismissal = %#v, %v", dismissed, err)
	}
	// P3 contract change: reattach never restores a dismissed member; only an
	// explicit new join does.
	if _, err := room.attachAgent(testAgentRequest("worker")); !errors.Is(err, ErrMemberDismissed) {
		t.Fatalf("reattach restored a dismissed member: %v", err)
	}
	// Dismissal is final: with rejoin off, an explicit new join is refused and
	// the dismissed member stays dismissed and out of every cohort.
	if refused, err := room.repo.EnrollAgent(room.ctx, testJoin("worker", "rejoin-1")); err != nil || refused.Outcome != JoinRefusedDismissed {
		t.Fatalf("rejoin after dismissal = %#v, %v", refused, err)
	}
	if current, err := room.repo.GetMember(room.ctx, worker.Member.ID); err != nil || current.Membership != MemberDismissed {
		t.Fatalf("dismissed member after rejoin attempt = %#v, %v", current, err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM channel_cohort_members
WHERE channel_id = ? AND member_id = ?`, 0, room.boot.Global.ID, worker.Member.ID)
	if _, err := room.repo.ArchiveChannel(room.ctx, coordinatorActor, room.boot.Global.ID, room.boot.Global.Revision); !errors.Is(err, ErrGlobalChannel) {
		t.Fatalf("global archive = %v", err)
	}
	archived, err := room.repo.ArchiveChannel(room.ctx, coordinatorActor, channel.ID, cohort.Channel.Revision)
	if err != nil || archived.Status != "archived" {
		t.Fatalf("archive = %#v, %v", archived, err)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, coordinatorActor, channel.ID, instruction.Revision, "changed"); !errors.Is(err, ErrChannelArchived) {
		t.Fatalf("archived instruction update = %v", err)
	}
	if profiled.Profile != ProfileCoordinator {
		t.Fatal("operator profile assignment did not persist")
	}
}

func TestInstructionEmptyTextUsesOrdinaryRevisionedUpdate(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "instructions-key", "instructions", "")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 0, "")
	if err != nil || initial.Text != "" || initial.Revision != 1 {
		t.Fatalf("initial empty instruction = %#v, %v", initial, err)
	}
	set, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, initial.Revision, "Review this")
	if err != nil {
		t.Fatal(err)
	}
	cleared, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, set.Revision, "")
	if err != nil || cleared.Text != "" || cleared.Revision != set.Revision+1 {
		t.Fatalf("cleared instruction = %#v, %v", cleared, err)
	}
	stored, err := room.repo.GetInstruction(room.ctx, channel.ID)
	if err != nil || stored != cleared {
		t.Fatalf("stored instruction = %#v, %v; want %#v", stored, err, cleared)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, set.Revision, "stale"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale update after clear = %v", err)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, cleared.Revision, " \t "); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("whitespace-only update = %v", err)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, cleared.Revision, string([]byte{0xff})); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("invalid UTF-8 update = %v", err)
	}
	assertCountArgs(t, room.store.DB(), `SELECT count(*) FROM durable_events
WHERE event_type = 'channel.instructions.updated' AND affected_entity_id = ?`, 3, channel.ID)
}

func TestDismissalClosesUnreadEntriesAndNotifiesSenders(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "delivery-dismissal")
	unread := simplifiedSend(t, room, agent.Member.ID, "unread-before-dismissal", "normal", "")
	handled := simplifiedSend(t, room, agent.Member.ID, "handled-before-dismissal", "normal", "")
	agentActor := ActorFromSession(agent.Issued.Session)
	if _, err := room.repo.AcknowledgeInbox(room.ctx, agentActor, agent.Member.ID, []string{handled.Message.ID}); err != nil {
		t.Fatal(err)
	}

	dismissed, err := dismissMember(room, room.actor, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	if dismissed.Result != DismissalDismissed {
		t.Fatalf("dismissal = %#v", dismissed)
	}
	if state := entryState(t, room, unread.Message.ID, agent.Member.ID); state != EntryClosed {
		t.Fatalf("unread entry = %s, want closed", state)
	}
	if state := entryState(t, room, handled.Message.ID, agent.Member.ID); state != EntryAcknowledged {
		t.Fatalf("acknowledged entry = %s, want acknowledged", state)
	}
	assertString(t, room.store.DB(), "SELECT closed_reason FROM mailbox_entries WHERE message_id = ?", ClosedRecipientDismissed, unread.Message.ID)
	assertString(t, room.store.DB(), "SELECT delivery_disposition || '/' || notice_disposition FROM member_dismissals WHERE dismissal_id = ?",
		"entries_closed/created", dismissed.DismissalID)
	// One self-contained notice to the sender, about the unread entry only.
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM mailbox_notices WHERE owner_member_id = ?", 1, room.boot.Human.ID)
	page, err := room.repo.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || len(page.Notices) != 1 {
		t.Fatalf("sender inbox = %#v, %v", page, err)
	}
	var body DeliveryClosedNotice
	if err := json.Unmarshal(page.Notices[0].Body, &body); err != nil {
		t.Fatal(err)
	}
	if body.MessageID != unread.Message.ID || body.RecipientMemberID != agent.Member.ID || body.ClosedReason != ClosedRecipientDismissed ||
		body.ChannelName != "global" || body.Excerpt != "unread-before-dismissal" {
		t.Fatalf("notice body = %#v", body)
	}
	// History is kept.
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM messages WHERE message_id IN (?, ?)", 2, unread.Message.ID, handled.Message.ID)
	if _, err := room.sessions.Authenticate(agent.Issued.Handle); !errors.Is(err, session.ErrSessionRevoked) {
		t.Fatalf("dismissed session authentication = %v", err)
	}
	// A late acknowledgment from the dismissed member is refused.
	if _, err := room.repo.AcknowledgeInbox(room.ctx, agentActor, agent.Member.ID, []string{unread.Message.ID}); err == nil {
		t.Fatal("late acknowledgment after dismissal was accepted")
	}
	again, err := dismissMember(room, room.actor, agent.Member.ID)
	if err != nil || again.Result != DismissalAlreadyDismissed || again.DismissalID != dismissed.DismissalID {
		t.Fatalf("second dismissal = %#v, %v", again, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM mailbox_notices WHERE owner_member_id = ?", 1, room.boot.Human.ID)
}

func TestDurableAuthorizationRejectsExpiredOrWrongInstanceActor(t *testing.T) {
	room := newRoomFixture(t)
	room.clock.Advance(90 * time.Second)
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "expired-key", "expired", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expired operator authorized: %v", err)
	}
	room.clock.Advance(-90 * time.Second)
	if _, err := room.store.DB().Exec("UPDATE logical_sessions SET server_instance_id = 'other' WHERE session_id = ?", room.actor.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "wrong-instance-key", "wrong-instance", ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("wrong-instance operator authorized: %v", err)
	}
}

func TestTerminalPersistenceRetriesAfterTransientDatabaseFailure(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "retry-terminal")
	stream, _, err := room.repo.RegisterLive(room.ctx, agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_session_terminal
BEFORE UPDATE OF status ON logical_sessions
WHEN OLD.session_id = '` + agent.Issued.Session.ID + `' AND OLD.status = 'active'
BEGIN SELECT RAISE(ABORT, 'injected terminal failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err == nil {
		t.Fatal("CloseSession succeeded through injected database failure")
	}
	select {
	case <-stream.Done():
	default:
		t.Fatal("in-memory close did not terminate live registration after durable failure")
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "active", agent.Issued.Session.ID)
	if _, err := room.store.DB().Exec("DROP TRIGGER fail_session_terminal"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
		t.Fatalf("retry pending terminal: %v", err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "closed", agent.Issued.Session.ID)
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Online {
		t.Fatalf("pending retry did not clear fence: %#v, %v", member, err)
	}
}

func TestAdministrativeMutationAndEventRollbackTogether(t *testing.T) {
	room := newRoomFixture(t)
	before := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_channel_activity
BEFORE INSERT ON activity_records WHEN NEW.action = 'channel.create'
BEGIN SELECT RAISE(ABORT, 'injected activity failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "must-rollback-key", "must-rollback", ""); err == nil {
		t.Fatal("CreateChannel succeeded through injected activity failure")
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channels WHERE name = ?", 0, "must-rollback")
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM idempotency_records WHERE operation = 'channel.create' AND idempotency_key = ?", 0, "must-rollback-key")
	if after := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); after != before {
		t.Fatalf("event committed without mutation: before=%d after=%d", before, after)
	}
}

func TestChannelCreateIdentityReplayAndReusableNames(t *testing.T) {
	room := newRoomFixture(t)
	first, err := room.repo.CreateChannel(room.ctx, room.actor, "create-1", " design ", "exact")
	if err != nil || first.Replayed || first.Name != "design" {
		t.Fatalf("first create = %#v, %v", first, err)
	}
	second, err := room.repo.CreateChannel(room.ctx, room.actor, "create-2", "design", "exact")
	if err != nil || second.Replayed || second.ID == first.ID {
		t.Fatalf("same-name distinct create = %#v, %v", second, err)
	}
	updated, err := room.repo.UpdateChannelMetadata(room.ctx, room.actor, first.ID, first.Revision, "renamed", "changed")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := room.repo.CreateChannel(room.ctx, room.actor, "create-1", "design", "exact")
	if err != nil || !replay.Replayed || replay.ID != first.ID || replay.Name != updated.Name || replay.Description != updated.Description {
		t.Fatalf("replay current channel = %#v, %v", replay, err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "create-1", "design", "changed"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed exact description replay = %v", err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "create-1", "other", "exact"); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("changed name replay = %v", err)
	}
	reused, err := room.repo.CreateChannel(room.ctx, room.actor, "create-3", "design", "another")
	if err != nil || reused.ID == first.ID || reused.ID == second.ID {
		t.Fatalf("reused name create = %#v, %v", reused, err)
	}
	if _, err := room.repo.UpdateChannelMetadata(room.ctx, room.actor, reused.ID, reused.Revision, "renamed", "another"); err != nil {
		t.Fatalf("rename to duplicate display name: %v", err)
	}
	if _, err := room.repo.UpdateChannelMetadata(room.ctx, room.actor, reused.ID, reused.Revision, "still-stale", "another"); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale rename = %v", err)
	}
	if _, err := room.repo.ArchiveChannel(room.ctx, room.actor, second.ID, second.Revision); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CreateChannel(room.ctx, room.actor, "create-4", "design", "exact"); err != nil {
		t.Fatalf("archived name reuse: %v", err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channels WHERE name = ?", 2, "design")
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'channel.created'", 5)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM idempotency_records WHERE operation = 'channel.create'", 4)
}

func TestConcurrentChannelCreateSameOperationCommitsOnce(t *testing.T) {
	room := newRoomFixture(t)
	const callers = 16
	results := make(chan ChannelCreateResult, callers)
	errorsCh := make(chan error, callers)
	var group sync.WaitGroup
	for range callers {
		group.Add(1)
		go func() {
			defer group.Done()
			value, err := room.repo.CreateChannel(room.ctx, room.actor, "concurrent-key", "same", "body")
			results <- value
			errorsCh <- err
		}()
	}
	group.Wait()
	close(results)
	close(errorsCh)
	for err := range errorsCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	var id string
	var created int
	for value := range results {
		if id == "" {
			id = value.ID
		}
		if value.ID != id {
			t.Fatalf("different ID on replay: %s != %s", value.ID, id)
		}
		if !value.Replayed {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("first creations = %d", created)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM channels WHERE name = ?", 1, "same")
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type = 'channel.created'", 2)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM idempotency_records WHERE operation = 'channel.create' AND idempotency_key = ?", 1, "concurrent-key")
}

func TestRestartReconciliationClearsDurablePresenceAndFences(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "restart")
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, validAgentStatus(room.clock.Now())); err != nil {
		t.Fatal(err)
	}
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := storage.OpenWithOptions(testProjectID, room.path, storage.Options{Now: room.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	newSessions, err := session.NewManager("instance-b", session.Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := New(room.ctx, store, newSessions, Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	member, err := restarted.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Online || member.CurrentSessionID != "" || member.LastOnlineAt.IsZero() || member.Presence != "offline" || member.Activity != nil {
		t.Fatalf("restart member = %#v, %v", member, err)
	}
	assertString(t, store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "revoked", agent.Issued.Session.ID)
	assertString(t, store.DB(), "SELECT close_code FROM logical_sessions WHERE session_id = ?", "server_restart", agent.Issued.Session.ID)
	assertCount(t, store.DB(), "SELECT count(*) FROM durable_events WHERE event_type LIKE 'session.%'", 0)
}

func TestRestartReconciliationClampsClockRegression(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "clock-regression")
	issuedAt := agent.Issued.Session.IssuedAt
	room.clock.Advance(-time.Hour)
	if err := room.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenWithOptions(testProjectID, room.path, storage.Options{Now: room.clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	newSessions, err := session.NewManager("instance-b", session.Config{Clock: room.clock})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(room.ctx, store, newSessions, Config{Clock: room.clock}); err != nil {
		t.Fatalf("restart under regressed clock: %v", err)
	}
	var closedAt int64
	if err := store.DB().QueryRow("SELECT closed_at_us FROM logical_sessions WHERE session_id = ?", agent.Issued.Session.ID).Scan(&closedAt); err != nil {
		t.Fatal(err)
	}
	if closedAt < issuedAt.UnixMicro() {
		t.Fatalf("terminal timestamp regressed: %d < %d", closedAt, issuedAt.UnixMicro())
	}
}

func testAgentRequest(subject string) AgentSessionRequest {
	return AgentSessionRequest{
		Subject:     AgentSubject{Namespace: "fixture/local", Value: subject},
		DisplayName: "Worker " + subject, Description: "test worker",
		AdapterID: "fixture", AdapterVersion: "1",
	}
}

// attachAgent is the fixture's agent attach. Managed requests use the managed
// path. BYOC requests reattach, first enrolling a subject that has never been
// managed and was never enrolled (as an explicit join or the M1 backfill
// would); dismissed, managed or released-managed subjects are left alone so
// tests observe the real reattach contract.
func (room *roomFixture) attachAgent(request AgentSessionRequest) (AgentAttachment, error) {
	if request.ManagedOwner != nil {
		return room.repo.IssueAgentSession(room.ctx, request)
	}
	var eligible int
	if err := room.store.DB().QueryRow(`SELECT count(*) FROM agent_members a JOIN members m USING(member_id)
WHERE a.connector_namespace = ? AND a.connector_subject_value = ?
  AND (m.status = 'dismissed' OR a.byoc_enrolled_at_us IS NOT NULL
       OR a.member_id IN (SELECT member_id FROM agent_control_owners))`,
		request.Subject.Namespace, request.Subject.Value).Scan(&eligible); err != nil {
		return AgentAttachment{}, err
	}
	if eligible == 0 {
		if _, err := room.repo.EnrollAgent(room.ctx, JoinRequest{
			Subject: request.Subject, DisplayName: request.DisplayName, Description: request.Description,
			AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, IdempotencyKey: "fixture-join",
		}); err != nil {
			return AgentAttachment{}, err
		}
	}
	return room.repo.ReattachAgentSession(room.ctx, request)
}

// mustRejoinAgent models an explicit new join (a fresh intent key), which is
// the only path that restores a dismissed member, followed by reattach.
func mustRejoinAgent(t *testing.T, room *roomFixture, subject, key string) AgentAttachment {
	t.Helper()
	request := testAgentRequest(subject)
	joined, err := room.repo.EnrollAgent(room.ctx, JoinRequest{
		Subject: request.Subject, DisplayName: request.DisplayName, Description: request.Description,
		AdapterID: request.AdapterID, AdapterVersion: request.AdapterVersion, IdempotencyKey: key,
	})
	if err != nil || joined.Outcome != JoinEnrolled || joined.Replayed {
		t.Fatalf("rejoin %#v, %v", joined, err)
	}
	attached, err := room.repo.ReattachAgentSession(room.ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	return attached
}

func mustAttachAgent(t *testing.T, room *roomFixture, subject string) AgentAttachment {
	t.Helper()
	attached, err := room.attachAgent(testAgentRequest(subject))
	if err != nil {
		t.Fatal(err)
	}
	return attached
}

func assertCount(t *testing.T, db *sql.DB, query string, want int) {
	t.Helper()
	if got := queryCount(t, db, query); got != want {
		t.Fatalf("count for %q = %d, want %d", query, got, want)
	}
}

func assertCountArgs(t *testing.T, db *sql.DB, query string, want int, args ...any) {
	t.Helper()
	var got int
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("count for %q = %d, want %d", query, got, want)
	}
}

func queryCount(t *testing.T, db *sql.DB, query string) int {
	t.Helper()
	var got int
	if err := db.QueryRow(query).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func assertString(t *testing.T, db *sql.DB, query, want string, args ...any) {
	t.Helper()
	var got string
	if err := db.QueryRow(query, args...).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("value for %q = %q, want %q", query, got, want)
	}
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

var dismissKeys int

// dismissMember dismisses at the member's current revision with a fresh key,
// as the CLI does on a first run.
func dismissMember(room *roomFixture, actor Actor, memberID string) (DismissalOutcome, error) {
	member, err := room.repo.GetMember(room.ctx, memberID)
	if err != nil {
		return DismissalOutcome{}, err
	}
	dismissKeys++
	return room.repo.DismissMember(room.ctx, actor, DismissRequest{
		MemberID: memberID, ExpectedRevision: member.Revision, Confirm: true,
		IdempotencyKey: fmt.Sprintf("test-dismiss-%d", dismissKeys),
	})
}
