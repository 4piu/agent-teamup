package chat

import (
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

type fakeLiveScheduler struct {
	mu     sync.Mutex
	timers []*fakeLiveTimer
}

type fakeLiveTimer struct {
	mu       sync.Mutex
	stopped  bool
	callback func()
}

func (scheduler *fakeLiveScheduler) AfterFunc(_ time.Duration, callback func()) LiveTimer {
	timer := &fakeLiveTimer{callback: callback}
	scheduler.mu.Lock()
	scheduler.timers = append(scheduler.timers, timer)
	scheduler.mu.Unlock()
	return timer
}

func (timer *fakeLiveTimer) Stop() bool {
	timer.mu.Lock()
	defer timer.mu.Unlock()
	wasActive := !timer.stopped
	timer.stopped = true
	return wasActive
}

// Fire deliberately runs even after Stop to model a callback that was already
// queued when replacement stopped its timer.
func (scheduler *fakeLiveScheduler) Fire(index int) {
	scheduler.mu.Lock()
	callback := scheduler.timers[index].callback
	scheduler.mu.Unlock()
	callback()
}

func (scheduler *fakeLiveScheduler) Count() int {
	scheduler.mu.Lock()
	defer scheduler.mu.Unlock()
	return len(scheduler.timers)
}

func validAgentStatus(at time.Time) AgentStatusRequest {
	return AgentStatusRequest{
		Status: "idle", ObservedAt: &at,
		NativeSupport: NativeSupport{Start: true, Queue: true},
	}
}

func currentAgentStatus(t *testing.T, room *roomFixture, memberID string) *CurrentAgentStatus {
	t.Helper()
	room.repo.live.mu.Lock()
	defer room.repo.live.mu.Unlock()
	member := room.repo.live.memberProjectionLocked(memberID)
	if member.AgentStatus == nil {
		return nil
	}
	status := cloneCurrentAgentStatus(*member.AgentStatus)
	return &status
}

func TestLookupSessionDoesNotRenewAndPersistsDiscoveredExpiry(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "nonrenewing-lookup")
	originalExpiry := agent.Issued.Session.ExpiresAt
	room.clock.Advance(10 * time.Second)
	lookedUp, err := room.repo.LookupSession(room.ctx, agent.Issued.Handle)
	if err != nil || !lookedUp.ExpiresAt.Equal(originalExpiry) {
		t.Fatalf("nonrenewing lookup = %#v, %v", lookedUp, err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "active", agent.Issued.Session.ID)

	room.clock.Advance(80 * time.Second)
	expired, err := room.repo.LookupSession(room.ctx, agent.Issued.Handle)
	if !errors.Is(err, session.ErrSessionExpired) || expired.Status != session.StatusExpired {
		t.Fatalf("expired lookup = %#v, %v", expired, err)
	}
	assertString(t, room.store.DB(), "SELECT status FROM logical_sessions WHERE session_id = ?", "expired", agent.Issued.Session.ID)
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Online || member.CurrentSessionID != "" {
		t.Fatalf("expired lookup did not clear presence/fence: %#v, %v", member, err)
	}
}

func TestLeaseAwarePresenceAndMultipleHumanSessions(t *testing.T) {
	room := newRoomFixture(t)
	second, err := room.repo.IssueOperatorSession(room.ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, room.operator.Handle); err != nil {
		t.Fatal(err)
	}
	human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || !human.Online || human.Presence != "online" || human.Activity != nil || human.DeliveryPaused || human.ControlMode != "" {
		t.Fatalf("human with second attached session = %#v, %v", human, err)
	}
	if _, err := room.repo.CloseSession(room.ctx, second.Handle); err != nil {
		t.Fatal(err)
	}
	human, err = room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || human.Online || human.Presence != "offline" || human.Activity != nil {
		t.Fatalf("human after final close = %#v, %v", human, err)
	}

	agent := mustAttachAgent(t, room, "lease-projection")
	room.clock.Advance(session.DefaultLeaseDuration)
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Online || member.Presence != "offline" {
		t.Fatalf("expired-but-unreaped member projected online: %#v, %v", member, err)
	}
	snapshot, err := room.repo.ReadDurableSnapshot(room.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, candidate := range snapshot.Members {
		if candidate.ID == agent.Member.ID && candidate.Online {
			t.Fatal("durable snapshot copied stale durable online state")
		}
	}
}

func TestAgentStatusCanonicalValidationAndReplacement(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "status-validation")
	request := validAgentStatus(room.clock.Now())
	first, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request)
	if err != nil {
		t.Fatal(err)
	}
	if first.MemberID != agent.Member.ID || first.Status != "idle" ||
		!first.PublishedAt.Equal(room.clock.Now()) {
		t.Fatalf("derived status fields = %#v", first)
	}
	retry := room.clock.Now().Add(-time.Second).In(time.FixedZone("fixture", -4*60*60))
	request.Status = "unavailable"
	room.clock.Advance(time.Second)
	observed := room.clock.Now()
	request.ObservedAt = &observed
	request.Reason = &Reason{Code: "quota", Summary: "Native input is temporarily unavailable.", RetryAt: &retry}
	request.NativeSupport = NativeSupport{Steer: true}
	published, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request)
	if err != nil {
		t.Fatal(err)
	}
	if published.Status != "unavailable" || published.Reason.RetryAt.Location() != time.UTC || !published.Reason.RetryAt.Equal(retry) || published.NativeSupport != request.NativeSupport {
		t.Fatalf("canonical unavailable/support publication = %#v", published)
	}
	// Request and response pointers cannot mutate the retained explanation.
	request.Reason.Summary = "mutated request"
	published.Reason.Code = "mutated_response"
	if current := currentAgentStatus(t, room, agent.Member.ID); current.Reason.Code != "quota" || current.Reason.Summary != "Native input is temporarily unavailable." {
		t.Fatalf("mutable caller data changed retained status: %#v", current)
	}
	room.clock.Advance(time.Second)
	request = validAgentStatus(room.clock.Now())
	request.Status = "busy"
	request.NativeSupport = NativeSupport{}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
	if current := currentAgentStatus(t, room, agent.Member.ID); current.Status != "busy" || current.Reason != nil || current.NativeSupport != (NativeSupport{}) {
		t.Fatalf("canonical replacement retained old reason/support: %#v", current)
	}
	if stale, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, AgentStatusRequest{Status: "unavailable", Reason: &Reason{Code: "quota", Summary: "Native quota unavailable."}, NativeSupport: NativeSupport{Queue: true}}); err != nil || stale.Status != "busy" || stale.Reason != nil || !stale.ObservedAt.Equal(room.clock.Now()) {
		t.Fatalf("unavailability without evidence erased the dated observation: %#v, %v", stale, err)
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, AgentStatusRequest{Status: "unknown", NativeSupport: NativeSupport{Queue: true}}); err != nil {
		t.Fatalf("unknown without work evidence = %v", err)
	}
	if current := currentAgentStatus(t, room, agent.Member.ID); current.Status != "busy" || !current.ObservedAt.Equal(room.clock.Now()) || current.NativeSupport != (NativeSupport{}) {
		t.Fatalf("missing evidence replaced the retained publication: %#v", current)
	}
}

func TestCanonicalMemberLiveDurableStatusAndPauseProjection(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "canonical-live")
	check := func(presence, status string, historical, paused bool) {
		t.Helper()
		member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
		if err != nil || member.Presence != presence || member.Activity == nil || member.Activity.Status != status || member.Activity.Historical != historical || member.DeliveryPaused != paused || member.Membership != MemberActive || member.ControlMode != "byoc" {
			t.Fatalf("ordinary member status = %#v, %v", member, err)
		}
		live, err := room.repo.ReadLiveSnapshot(room.ctx)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, candidate := range live.Members {
			if candidate.MemberID == agent.Member.ID {
				found = true
				if candidate.Member.Presence != presence || candidate.Member.Activity == nil || candidate.Member.Activity.Status != status || candidate.Member.Activity.Historical != historical || candidate.Member.DeliveryPaused != paused {
					t.Fatalf("live status disagrees: %#v", candidate)
				}
			}
		}
		if !found {
			t.Fatal("live roster lost active agent")
		}
		durable, err := room.repo.ReadDurableSnapshot(room.ctx)
		if err != nil {
			t.Fatal(err)
		}
		found = false
		for _, candidate := range durable.Members {
			if candidate.ID == agent.Member.ID {
				found = true
				if candidate.Presence != presence || candidate.Activity == nil || candidate.Activity.Status != status || candidate.Activity.Historical != historical || candidate.DeliveryPaused != paused {
					t.Fatalf("snapshot status disagrees: %#v", candidate)
				}
			}
		}
		if !found {
			t.Fatal("snapshot roster lost active agent")
		}
	}
	check("online", "unknown", false, false)
	for _, status := range []string{"idle", "busy", "unavailable", "unknown"} {
		simplifiedStatus(t, room, agent, status, NativeSupport{Start: true})
		check("online", status, false, false)
	}
	simplifiedStatus(t, room, agent, "busy", NativeSupport{Start: true})
	fence, err := room.repo.ManagedFence(room.ctx, ManagedServiceActor{Actor: room.actor}, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: 0, OperationToken: "canonical-pause"})
	if err != nil {
		t.Fatal(err)
	}
	check("online", "busy", false, true)
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	check("offline", "busy", true, true)
	if _, err := room.repo.ManagedRelease(room.ctx, ManagedServiceActor{Actor: room.actor}, agent.Member.ID, ManagedFenceRequest{ExpectedRevision: fence.Fence.Revision, OperationToken: "canonical-pause"}); err != nil {
		t.Fatal(err)
	}
	check("offline", "busy", true, false)
}

func TestAgentStatusAuthenticationAndReplacedSessionCallbacks(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	request := validAgentStatus(room.clock.Now())
	if _, err := room.repo.PublishAgentStatus(room.ctx, room.operator.Handle, request); !errors.Is(err, ErrForbidden) {
		t.Fatalf("operator published agent evidence: %v", err)
	}
	old := mustAttachAgent(t, room, "status-replacement")
	if _, err := room.repo.PublishAgentStatus(room.ctx, old.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
	stream, _, err := room.repo.RegisterLive(room.ctx, old.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, old.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stream.Done():
	default:
		t.Fatal("old attachment retained live authority")
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, old.Issued.Handle, request); !errors.Is(err, session.ErrSessionClosed) {
		t.Fatalf("closed attachment published status: %v", err)
	}
	if _, _, err := room.repo.RegisterLive(room.ctx, old.Issued.Handle); !errors.Is(err, session.ErrSessionClosed) {
		t.Fatalf("closed attachment registered stream: %v", err)
	}
	reattached := mustAttachAgent(t, room, "status-replacement")
	if reattached.Member.ID != old.Member.ID {
		t.Fatal("logical session replacement changed identity")
	}
	// The new session starts without the old session's observation.
	if current := currentAgentStatus(t, room, old.Member.ID); current != nil {
		t.Fatalf("new session inherited the old status: %#v", current)
	}
	if member, err := room.repo.GetMember(room.ctx, old.Member.ID); err != nil || member.Activity == nil || member.Activity.Status != "idle" || !member.Activity.Historical {
		t.Fatalf("new session member status = %#v, %v", member, err)
	}
	request.Status = "busy"
	request.NativeSupport = NativeSupport{Steer: true}
	if _, err := room.repo.PublishAgentStatus(room.ctx, reattached.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
	if scheduler.Count() != 0 {
		t.Fatalf("status publication scheduled %d timers", scheduler.Count())
	}
	current := currentAgentStatus(t, room, old.Member.ID)
	if current == nil || current.Status != "busy" || current.NativeSupport != request.NativeSupport {
		t.Fatalf("current evidence = %#v", current)
	}
}

// A published status is the last observation: it stays, unchanged and
// without live events, until the same session publishes again or goes
// offline. The session is kept alive so that the 90-second lease is not what
// the test observes.
func TestAgentStatusPersistsUntilReplacedAndProjectByteCap(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	agent := mustAttachAgent(t, room, "status-persistence")
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	if status := currentAgentStatus(t, room, agent.Member.ID); status != nil {
		t.Fatalf("status before any publication = %#v", status)
	}
	if member, err := room.repo.GetMember(room.ctx, agent.Member.ID); err != nil || member.Activity == nil || member.Activity.Status != "unknown" {
		t.Fatalf("member before any publication = %#v, %v", member, err)
	}
	retry := room.clock.Now().Add(time.Hour)
	observed := room.clock.Now()
	unavailable := AgentStatusRequest{Status: "unavailable", ObservedAt: &observed, Reason: &Reason{Code: "rate_limited", Summary: "Rate limited.", RetryAt: &retry}}
	for _, request := range []AgentStatusRequest{validAgentStatus(room.clock.Now()), func() AgentStatusRequest {
		busy := validAgentStatus(room.clock.Now())
		busy.Status = "busy"
		return busy
	}(), unavailable} {
		observed := room.clock.Now()
		request.ObservedAt = &observed
		published, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.DrainLive(observer); err != nil {
			t.Fatal(err)
		}
		timers := scheduler.Count()
		for step := 0; step < 5; step++ {
			room.clock.Advance(45 * time.Second)
			if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); err != nil {
				t.Fatal(err)
			}
		}
		if scheduler.Count() != timers {
			t.Fatalf("%s publication scheduled a status timer", request.Status)
		}
		status := currentAgentStatus(t, room, agent.Member.ID)
		if status == nil || status.Status != published.Status || !reflect.DeepEqual(status.Reason, published.Reason) ||
			!reflect.DeepEqual(status.ObservedAt, published.ObservedAt) {
			t.Fatalf("%s status changed without a publication: %#v", request.Status, status)
		}
		member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
		if err != nil || member.Activity == nil || member.Activity.Status != request.Status || !member.Online || !reflect.DeepEqual(member.Activity.Reason, published.Reason) {
			t.Fatalf("%s member projection = %#v, %v", request.Status, member, err)
		}
		if events, err := room.repo.DrainLive(observer); err != nil || len(events) != 0 {
			t.Fatalf("%s status emitted events without a publication: %#v, %v", request.Status, events, err)
		}
	}

	// An observer that loses trust publishes unknown, which replaces the
	// known state; old evidence is kept as published, not decayed.
	lostAt := room.clock.Now()
	lost := AgentStatusRequest{Status: "unknown", ObservedAt: &lostAt, Reason: &Reason{Code: "observer_reset", Summary: "The observer lost its lifecycle record."}}
	if status, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, lost); err != nil || status.Status != "unknown" {
		t.Fatalf("observer loss = %#v, %v", status, err)
	}
	for step := 0; step < 5; step++ {
		room.clock.Advance(45 * time.Second)
		if _, err := room.repo.Heartbeat(room.ctx, agent.Issued.Handle); err != nil {
			t.Fatal(err)
		}
	}
	if status := currentAgentStatus(t, room, agent.Member.ID); status == nil || status.Status != "unknown" ||
		status.Reason == nil || status.Reason.Code != "observer_reset" || status.ObservedAt == nil || !status.ObservedAt.Equal(lostAt) {
		t.Fatalf("observer loss did not persist with its reason and time: %#v", status)
	}
	old := validAgentStatus(room.clock.Now().Add(-10 * time.Minute))
	if status, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, old); err != nil ||
		status.Status != "unknown" || !status.ObservedAt.Equal(lostAt) {
		t.Fatalf("old observation = %#v, %v", status, err)
	}

	secondAgent := mustAttachAgent(t, room, "status-byte-cap")
	room.repo.live.mu.Lock()
	room.repo.live.config.MaxStatusBytes = room.repo.live.statusBytes
	room.repo.live.mu.Unlock()
	if _, err := room.repo.PublishAgentStatus(room.ctx, secondAgent.Issued.Handle, validAgentStatus(room.clock.Now())); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("project status byte cap = %v", err)
	}
}

func TestLiveRegisterCaptureOrderingLimitsOverflowAndOldToken(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{
		MaxSubscribers: 2, MaxBufferEvents: 4,
	}})
	registration, authenticated, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil || !authenticated.ExpiresAt.Equal(room.operator.Session.ExpiresAt) {
		t.Fatalf("register = %#v, %#v, %v", registration, authenticated, err)
	}
	secondRegistration, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatalf("second same-session registration = %v", err)
	}
	secondSession, err := room.repo.IssueOperatorSession(room.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := room.repo.RegisterLive(room.ctx, secondSession.Handle); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("project registration cap = %v", err)
	}
	thirdSession, err := room.repo.IssueOperatorSession(room.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := room.repo.RegisterLive(room.ctx, thirdSession.Handle); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("project registration cap = %v", err)
	}
	room.repo.UnregisterLive(secondRegistration)
	agent, _, err := room.repo.FindOrCreateAgent(room.ctx,
		AgentSubject{Namespace: "fixture/local", Value: "capture-race"}, "Capture race", "")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := room.repo.CaptureLive(room.ctx, registration)
	if err != nil {
		t.Fatal(err)
	}
	foundAgent := false
	for _, member := range snapshot.Members {
		if member.MemberID == agent.ID {
			foundAgent = true
		}
	}
	if !foundAgent {
		t.Fatalf("register-before-capture lost member: %#v", snapshot)
	}
	if events, err := room.repo.DrainLive(registration); err != nil || len(events) != 0 {
		t.Fatalf("captured prefix was not discarded: %#v, %v", events, err)
	}
	if err := room.repo.SetLiveRuntime("stopping", false); err != nil {
		t.Fatal(err)
	}
	if err := room.repo.SetLiveRuntime("ready", true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-registration.Wake():
	default:
		t.Fatal("live updates did not signal wake")
	}
	select {
	case <-registration.Wake():
		t.Fatal("wake signal was not coalesced")
	default:
	}
	events, err := room.repo.DrainLive(registration)
	if err != nil || len(events) != 2 || events[0].Runtime.State != "stopping" || events[1].Runtime.State != "ready" {
		t.Fatalf("ordered runtime replacements = %#v, %v", events, err)
	}
	room.repo.UnregisterLive(registration)
	room.repo.UnregisterLive(registration)
	replacement, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	room.repo.UnregisterLive(registration)
	if err := room.repo.SetLiveRuntime("stopping", true); err != nil {
		t.Fatal(err)
	}
	if events, err := room.repo.DrainLive(replacement); err != nil || len(events) != 1 {
		t.Fatalf("old token affected new registration: %#v, %v", events, err)
	}
	room.repo.UnregisterLive(replacement)

	overflowRoom := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{MaxBufferEvents: 1}})
	overflow, _, err := overflowRoom.repo.RegisterLive(overflowRoom.ctx, overflowRoom.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := overflowRoom.repo.CaptureLive(overflowRoom.ctx, overflow); err != nil {
		t.Fatal(err)
	}
	_ = overflowRoom.repo.SetLiveRuntime("stopping", false)
	_ = overflowRoom.repo.SetLiveRuntime("ready", false)
	select {
	case <-overflow.Done():
	case <-time.After(time.Second):
		t.Fatal("overflow did not terminate registration")
	}
	if _, err := overflowRoom.repo.DrainLive(overflow); !errors.Is(err, ErrLiveOverflow) {
		t.Fatalf("overflow termination = %v", err)
	}
}

func TestLiveAllowsMoreThanFourStreamsPerSessionAndKeepsRoomLimit(t *testing.T) {
	room := newRoomFixture(t)
	registrations := make([]LiveRegistration, 0, DefaultMaxLiveSubscribers)
	for index := 0; index < DefaultMaxLiveSubscribers; index++ {
		registration, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
		if err != nil {
			t.Fatalf("same-session stream %d = %v", index+1, err)
		}
		registrations = append(registrations, registration)
	}
	if _, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("stream 65 = %v", err)
	}
	for _, registration := range registrations {
		room.repo.UnregisterLive(registration)
	}
}

func TestReplacementDrainsFinalConnectionClosedBeforeEndingStream(t *testing.T) {
	room := newRoomFixture(t)
	first := mustAttachAgent(t, room, "replacement-stream")
	stream, _, err := room.repo.RegisterLive(room.ctx, first.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CaptureLive(room.ctx, stream); err != nil {
		t.Fatal(err)
	}
	if _, err := room.attachAgent(testAgentRequest("replacement-stream")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stream.Wake():
	default:
		t.Fatal("replacement did not wake the old stream")
	}
	events, err := room.repo.DrainLive(stream)
	if err != nil || len(events) != 1 || events[0].Kind != "connection.closed" || events[0].Connection == nil ||
		events[0].Connection.Type != "connection.closed" || events[0].Connection.Reason != "replaced" {
		t.Fatalf("replacement terminal events = %#v, %v", events, err)
	}
	select {
	case <-stream.Done():
	default:
		t.Fatal("old stream remained open after its terminal event was drained")
	}
	if _, err := room.repo.DrainLive(stream); !errors.Is(err, ErrLiveSessionEnded) {
		t.Fatalf("post-drain terminal error = %v", err)
	}
}

func TestReadLiveSnapshotConsumesNoRegistrationCapacity(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{MaxSubscribers: 1}})
	first, err := room.repo.ReadLiveSnapshot(room.ctx)
	if err != nil || len(first.Members) != 1 || first.Members[0].MemberID != room.boot.Human.ID {
		t.Fatalf("best-effort live snapshot = %#v, %v", first, err)
	}
	second, err := room.repo.ReadLiveSnapshot(room.ctx)
	if err != nil || len(second.Members) != 1 {
		t.Fatalf("second best-effort live snapshot = %#v, %v", second, err)
	}
	registration, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatalf("snapshot consumed registration capacity: %v", err)
	}
	room.repo.UnregisterLive(registration)
}

func TestLiveTerminalCancellationDismissalAndStatusCleanup(t *testing.T) {
	room := newRoomFixture(t)
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CaptureLive(room.ctx, observer); err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "dismiss-live")
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, validAgentStatus(room.clock.Now())); err != nil {
		t.Fatal(err)
	}
	agentStream, _, err := room.repo.RegisterLive(room.ctx, agent.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = room.repo.DrainLive(observer)
	dismissed, err := dismissMember(room, room.actor, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	events, err := room.repo.DrainLive(observer)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Member == nil || events[0].Member.MemberID != dismissed.Member.ID ||
		events[0].Member.Online || events[0].Member.AgentStatus != nil {
		t.Fatalf("dismissal replacement = %#v", events)
	}
	if status := currentAgentStatus(t, room, agent.Member.ID); status != nil {
		t.Fatalf("dismissal retained status: %#v", status)
	}
	select {
	case <-agentStream.Done():
	default:
		t.Fatal("dismissal did not terminate the agent stream")
	}

	unattached, err := room.repo.IssueOperatorSession(room.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	terminal, _, err := room.repo.RegisterLive(room.ctx, unattached.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CloseSession(room.ctx, unattached.Handle); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.CaptureLive(room.ctx, terminal); !errors.Is(err, ErrLiveSessionEnded) {
		t.Fatalf("terminal registration captured a snapshot: %v", err)
	}
	select {
	case <-terminal.Done():
	case <-time.After(time.Second):
		t.Fatal("unattached operator close did not terminate registration")
	}
	if _, err := room.repo.DrainLive(terminal); !errors.Is(err, ErrLiveSessionEnded) {
		t.Fatalf("terminal registration error = %v", err)
	}
	fenced := mustAttachAgent(t, room, "fenced-live")
	if _, err := room.repo.PublishAgentStatus(room.ctx, fenced.Issued.Handle, validAgentStatus(room.clock.Now())); err != nil {
		t.Fatal(err)
	}
	fencedStream, _, err := room.repo.RegisterLive(room.ctx, fenced.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.store.DB().Exec("UPDATE agent_members SET current_session_id = NULL WHERE member_id = ?", fenced.Member.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.LookupSession(room.ctx, fenced.Issued.Handle); !errors.Is(err, ErrSessionFence) {
		t.Fatalf("fence replacement lookup = %v", err)
	}
	select {
	case <-fencedStream.Done():
	default:
		t.Fatal("fence replacement did not terminate stream")
	}
	if status := currentAgentStatus(t, room, fenced.Member.ID); status != nil {
		t.Fatalf("fence replacement retained status: %#v", status)
	}
	detaching := mustAttachAgent(t, room, "detaching-live")
	if _, err := room.repo.PublishAgentStatus(room.ctx, detaching.Issued.Handle, validAgentStatus(room.clock.Now())); err != nil {
		t.Fatal(err)
	}
	detachingStream, _, err := room.repo.RegisterLive(room.ctx, detaching.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.DetachCurrentSession(room.ctx, room.actor, detaching.Member.ID, detaching.Member.Revision); err != nil {
		t.Fatal(err)
	}
	select {
	case <-detachingStream.Done():
	default:
		t.Fatal("detach did not terminate the agent stream")
	}
	if status := currentAgentStatus(t, room, detaching.Member.ID); status != nil {
		t.Fatalf("detach retained status: %#v", status)
	}

	expiring := mustAttachAgent(t, room, "expiring-live")
	if _, err := room.repo.PublishAgentStatus(room.ctx, expiring.Issued.Handle, validAgentStatus(room.clock.Now())); err != nil {
		t.Fatal(err)
	}
	expiringStream, _, err := room.repo.RegisterLive(room.ctx, expiring.Issued.Handle)
	if err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(session.DefaultLeaseDuration)
	if _, err := room.repo.ReapExpiredSessions(room.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-expiringStream.Done():
	default:
		t.Fatal("expiry did not terminate the agent stream")
	}
	if status := currentAgentStatus(t, room, expiring.Member.ID); status != nil {
		t.Fatalf("expiry retained status: %#v", status)
	}

	shutdownRoom := newRoomFixture(t)
	shutdownStream, _, err := shutdownRoom.repo.RegisterLive(shutdownRoom.ctx, shutdownRoom.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	if err := shutdownRoom.repo.ShutdownSessions(shutdownRoom.ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-shutdownStream.Done():
	default:
		t.Fatal("shutdown did not terminate registrations")
	}
}

func TestStatusValidationBounds(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "status-bounds")
	cases := []struct {
		name   string
		change func(*AgentStatusRequest)
	}{
		{"unknown status", func(request *AgentStatusRequest) { request.Status = "blocked" }},
		{"membership status", func(request *AgentStatusRequest) { request.Status = "active" }},
		{"human online status", func(request *AgentStatusRequest) { request.Status = "online" }},
		{"connector offline status", func(request *AgentStatusRequest) { request.Status = "offline" }},
		{"idle without observation", func(request *AgentStatusRequest) { request.ObservedAt = nil }},
		{"busy without observation", func(request *AgentStatusRequest) { request.Status = "busy"; request.ObservedAt = nil }},
		{"zero observation", func(request *AgentStatusRequest) { observed := time.Time{}; request.ObservedAt = &observed }},
		{"future observation", func(request *AgentStatusRequest) {
			observed := room.clock.Now().Add(DefaultAgentEvidenceSkew + time.Nanosecond)
			request.ObservedAt = &observed
		}},
		{"unavailable without reason", func(request *AgentStatusRequest) { request.Status = "unavailable" }},
		{"reason code", func(request *AgentStatusRequest) {
			request.Reason = &Reason{Code: "Not Safe", Summary: "Native input unavailable."}
		}},
		{"empty summary", func(request *AgentStatusRequest) { request.Reason = &Reason{Code: "native_unavailable"} }},
		{"reason code too long", func(request *AgentStatusRequest) {
			request.Reason = &Reason{Code: strings.Repeat("x", 65), Summary: "Native input unavailable."}
		}},
		{"summary too long", func(request *AgentStatusRequest) {
			request.Reason = &Reason{Code: "native_unavailable", Summary: strings.Repeat("x", maxAgentDiagnosticBytes+1)}
		}},
		{"invalid UTF-8", func(request *AgentStatusRequest) {
			request.Reason = &Reason{Code: "native_unavailable", Summary: string([]byte{0xff})}
		}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			request := validAgentStatus(room.clock.Now())
			test.change(&request)
			if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("invalid canonical publication = %v", err)
			}
		})
	}
	request := validAgentStatus(room.clock.Now())
	request.Reason = &Reason{Code: strings.Repeat("x", 64), Summary: strings.Repeat("x", maxAgentDiagnosticBytes)}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); err != nil {
		t.Fatalf("bounded reason rejected at exact limit: %v", err)
	}
}
