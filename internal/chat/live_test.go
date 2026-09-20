package chat

import (
	"encoding/json"
	"errors"
	"fmt"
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
		Methods: []AgentMethod{{
			MethodID: "fixture.connector/queue", ContractVersion: 1,
			DisplayLabel: "Queue", ArgumentsSchema: json.RawMessage(`{"type":"object","properties":{"a":{"type":"string"}}}`),
			MaximumArgumentsBytes: 1024, SuccessBoundary: "Accepted by the fixture.",
		}},
		Availability: AgentAvailability{State: "available", EvidenceAt: at},
		WorkState:    "idle",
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
	if err != nil || !human.Online {
		t.Fatalf("human with second attached session = %#v, %v", human, err)
	}
	if _, err := room.repo.CloseSession(room.ctx, second.Handle); err != nil {
		t.Fatal(err)
	}
	human, err = room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || human.Online {
		t.Fatalf("human after final close = %#v, %v", human, err)
	}

	agent := mustAttachAgent(t, room, "lease-projection")
	room.clock.Advance(session.DefaultLeaseDuration)
	member, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || member.Online {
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

func TestAgentStatusValidationCanonicalOverlapAndRemoval(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "status-validation")
	request := validAgentStatus(room.clock.Now())
	request.Methods[0].ArgumentsSchema = json.RawMessage(`{
  "$schema":"https://json-schema.org/draft/2020-12/schema",
  "properties":{"a":{"$ref":"#/$defs/a"}},
  "$defs":{"a":{"type":"string","$dynamicAnchor":"meta"}},"type":"object"}`)
	first, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request)
	if err != nil {
		t.Fatal(err)
	}
	if first.MemberID != agent.Member.ID || !first.PublishedAt.Equal(room.clock.Now()) ||
		!first.FreshUntil.Equal(room.clock.Now().Add(DefaultAgentStatusFreshness)) {
		t.Fatalf("derived status fields = %#v", first)
	}
	if first.Methods[0].ResultSchema != nil {
		t.Fatal("omitted result schema did not remain omitted")
	}

	reordered := request
	reordered.Methods = append([]AgentMethod(nil), request.Methods...)
	reordered.Methods[0].ArgumentsSchema = json.RawMessage(`{"type":"object","$defs":{"a":{"$dynamicAnchor":"meta","type":"string"}},"properties":{"a":{"$ref":"#/$defs/a"}},"$schema":"https://json-schema.org/draft/2020-12/schema"}`)
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, reordered); err != nil {
		t.Fatalf("canonical-equivalent schema conflicted: %v", err)
	}

	changed := reordered
	changed.Methods = append([]AgentMethod(nil), reordered.Methods...)
	changed.Methods[0].ArgumentsSchema = json.RawMessage(`{"type":"object","properties":{"a":{"type":"number"}}}`)
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed overlapping contract = %v", err)
	}
	presentResult := reordered
	presentResult.Methods = append([]AgentMethod(nil), reordered.Methods...)
	presentResult.Methods[0].ResultSchema = json.RawMessage(`{}`)
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, presentResult); !errors.Is(err, ErrConflict) {
		t.Fatalf("omitted/present result schema = %v", err)
	}
	removed := reordered
	removed.Methods = []AgentMethod{}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, removed); err != nil {
		t.Fatal(err)
	}
	if status := currentAgentStatus(t, room, agent.Member.ID); status == nil || status.Methods == nil || len(status.Methods) != 0 {
		t.Fatalf("empty method removal was not retained as []: %#v", status)
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, reordered); err != nil {
		t.Fatalf("remove/re-add of the identical contract failed: %v", err)
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, presentResult); !errors.Is(err, ErrConflict) {
		t.Fatalf("remove/re-add redefined the session contract: %v", err)
	}
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	reattached, err := room.repo.IssueAgentSession(room.ctx, testAgentRequest("status-validation"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, reattached.Issued.Handle, presentResult); err != nil {
		t.Fatalf("fresh logical session retained the old contract cache: %v", err)
	}

	invalidCases := []AgentStatusRequest{}
	externalRef := validAgentStatus(room.clock.Now())
	externalRef.Methods[0].ArgumentsSchema = json.RawMessage(`{"$ref":"https://example.invalid/schema"}`)
	invalidCases = append(invalidCases, externalRef)
	dynamicExternal := validAgentStatus(room.clock.Now())
	dynamicExternal.Methods[0].ArgumentsSchema = json.RawMessage(`{"items":{"$dynamicRef":"other.json#thing"}}`)
	invalidCases = append(invalidCases, dynamicExternal)
	future := validAgentStatus(room.clock.Now().Add(DefaultAgentEvidenceSkew + time.Nanosecond))
	invalidCases = append(invalidCases, future)
	retryBefore := validAgentStatus(room.clock.Now())
	retryAt := room.clock.Now().Add(-time.Second)
	retryBefore.Availability.RetryAt = &retryAt
	invalidCases = append(invalidCases, retryBefore)
	badSummary := validAgentStatus(room.clock.Now())
	badSummary.Availability.Summary = string([]byte{0xff})
	invalidCases = append(invalidCases, badSummary)
	duplicate := validAgentStatus(room.clock.Now())
	duplicate.Methods = append(duplicate.Methods, duplicate.Methods[0])
	invalidCases = append(invalidCases, duplicate)
	for index, invalid := range invalidCases {
		if _, err := room.repo.PublishAgentStatus(room.ctx, reattached.Issued.Handle, invalid); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("invalid status case %d = %v", index, err)
		}
	}
}

func TestAgentMethodContractsAreCanonicalComparableAndAvailabilityIndependent(t *testing.T) {
	room := newRoomFixture(t)
	first := mustAttachAgent(t, room, "contract-first")
	second := mustAttachAgent(t, room, "contract-second")

	firstStatus := validAgentStatus(room.clock.Now())
	firstStatus.Availability.State = "unavailable"
	firstStatus.WorkState = "waiting"
	firstStatus.Methods[0].ArgumentsSchema = json.RawMessage(`{
  "type":"object",
  "required":["value"],
  "properties":{"value":{"type":"integer"}},
  "additionalProperties":false
}`)
	firstStatus.Methods[0].ResultSchema = json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}}}`)
	secondStatus := validAgentStatus(room.clock.Now())
	secondStatus.Availability.State = "unknown"
	secondStatus.WorkState = "unknown"
	secondStatus.Methods[0].ArgumentsSchema = json.RawMessage(`{"additionalProperties":false,"properties":{"value":{"type":"integer"}},"required":["value"],"type":"object"}`)
	secondStatus.Methods[0].ResultSchema = json.RawMessage(`{"properties":{"ok":{"type":"boolean"}},"type":"object"}`)

	if _, err := room.repo.PublishAgentStatus(room.ctx, first.Issued.Handle, firstStatus); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, second.Issued.Handle, secondStatus); err != nil {
		t.Fatal(err)
	}
	firstContract, ok := room.repo.live.currentMethodContract(
		first.Member.ID, first.Issued.Session.ID, "fixture.connector/queue", 1, room.clock.Now(),
	)
	if !ok {
		t.Fatal("unavailable agent's current advertised contract was gated")
	}
	secondContract, ok := room.repo.live.currentMethodContract(
		second.Member.ID, second.Issued.Session.ID, "fixture.connector/queue", 1, room.clock.Now(),
	)
	if !ok {
		t.Fatal("unknown agent's current advertised contract was gated")
	}
	if !equalAgentMethodContract(firstContract.method, secondContract.method) {
		t.Fatalf("canonical-equivalent recipient contracts differ:\n%#v\n%#v", firstContract.method, secondContract.method)
	}
	if _, err := validateContractObject(json.RawMessage(`{"value":1}`), firstContract.method.MaximumArgumentsBytes, firstContract.arguments); err != nil {
		t.Fatalf("valid arguments rejected: %v", err)
	}
	if _, err := validateContractObject(json.RawMessage(`{"value":"one"}`), firstContract.method.MaximumArgumentsBytes, firstContract.arguments); err == nil {
		t.Fatal("invalid arguments accepted")
	}
}

func TestAgentMethodSessionCacheIsBoundedByCountAndProjectBytes(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "contract-rotation")
	for index := 0; index < maxAgentMethods; index++ {
		request := validAgentStatus(room.clock.Now())
		request.Methods[0].MethodID = fmt.Sprintf("fixture.connector/method-%02d", index)
		if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); err != nil {
			t.Fatalf("publish unique contract %d: %v", index, err)
		}
	}
	overflow := validAgentStatus(room.clock.Now())
	overflow.Methods[0].MethodID = "fixture.connector/method-overflow"
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, overflow); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("33rd lifetime contract = %v", err)
	}

	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	room.repo.live.mu.Lock()
	if room.repo.live.statusBytes != 0 {
		room.repo.live.mu.Unlock()
		t.Fatalf("closed session retained %d status/contract bytes", room.repo.live.statusBytes)
	}
	room.repo.live.mu.Unlock()

	byteAgent := mustAttachAgent(t, room, "contract-byte-budget")
	first := validAgentStatus(room.clock.Now())
	first.Methods[0].ArgumentsSchema = json.RawMessage(`{"type":"object","description":"retained contract bytes"}`)
	if _, err := room.repo.PublishAgentStatus(room.ctx, byteAgent.Issued.Handle, first); err != nil {
		t.Fatal(err)
	}
	empty := validAgentStatus(room.clock.Now())
	empty.Methods = []AgentMethod{}
	if _, err := room.repo.PublishAgentStatus(room.ctx, byteAgent.Issued.Handle, empty); err != nil {
		t.Fatal(err)
	}
	second := validAgentStatus(room.clock.Now())
	second.Methods[0].MethodID = "fixture.connector/second"
	prepared, err := prepareAgentStatus(byteAgent.Member.ID, second, room.clock.Now(), room.repo.live.config)
	if err != nil {
		t.Fatal(err)
	}
	room.repo.live.mu.Lock()
	record := room.repo.live.statuses[byteAgent.Member.ID]
	prospective := room.repo.live.statusBytes - len(record.canonical) - record.contractBytes +
		len(prepared.canonical) + record.contractBytes + compiledContractBytes(prepared.compiledMethods)
	room.repo.live.config.MaxStatusBytes = prospective - 1
	room.repo.live.mu.Unlock()
	if _, err := room.repo.PublishAgentStatus(room.ctx, byteAgent.Issued.Handle, second); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("rotated contract exceeding project byte cap = %v", err)
	}
}

func TestAgentStatusFreshnessStaleTimerAndProjectByteCap(t *testing.T) {
	scheduler := &fakeLiveScheduler{}
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: scheduler.AfterFunc}})
	firstAgent := mustAttachAgent(t, room, "status-freshness")
	request := validAgentStatus(room.clock.Now())
	if _, err := room.repo.PublishAgentStatus(room.ctx, firstAgent.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(30 * time.Second)
	replacement := validAgentStatus(room.clock.Now())
	replacement.Availability.State = "degraded"
	if _, err := room.repo.PublishAgentStatus(room.ctx, firstAgent.Issued.Handle, replacement); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(31 * time.Second)
	scheduler.Fire(0)
	if status := currentAgentStatus(t, room, firstAgent.Member.ID); status == nil || status.Availability.State != "degraded" {
		t.Fatalf("stale timer overwrote replacement: %#v", status)
	}
	if _, err := room.repo.Heartbeat(room.ctx, firstAgent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(30 * time.Second)
	scheduler.Fire(1)
	if status := currentAgentStatus(t, room, firstAgent.Member.ID); status == nil || status.Availability.State != "unknown" || status.WorkState != "unknown" {
		t.Fatalf("freshness did not decay: %#v", status)
	}

	beforeTimers := scheduler.Count()
	oldEvidence := validAgentStatus(room.clock.Now().Add(-DefaultAgentStatusFreshness - time.Second))
	if status, err := room.repo.PublishAgentStatus(room.ctx, firstAgent.Issued.Handle, oldEvidence); err != nil ||
		status.Availability.State != "unknown" || status.WorkState != "unknown" {
		t.Fatalf("already stale publication = %#v, %v", status, err)
	}
	if scheduler.Count() != beforeTimers {
		t.Fatal("already stale publication scheduled a freshness timer")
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
		MaxSubscribers: 2, MaxStreamsPerSession: 1, MaxBufferEvents: 4,
	}})
	registration, authenticated, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil || !authenticated.ExpiresAt.Equal(room.operator.Session.ExpiresAt) {
		t.Fatalf("register = %#v, %#v, %v", registration, authenticated, err)
	}
	if _, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("per-session registration cap = %v", err)
	}
	secondSession, err := room.repo.IssueOperatorSession(room.ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	secondRegistration, _, err := room.repo.RegisterLive(room.ctx, secondSession.Handle)
	if err != nil {
		t.Fatal(err)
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
	dismissed, err := room.repo.DismissMember(room.ctx, room.actor, agent.Member.ID)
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
	tooMany := validAgentStatus(room.clock.Now())
	tooMany.Methods = make([]AgentMethod, 33)
	for index := range tooMany.Methods {
		method := validAgentStatus(room.clock.Now()).Methods[0]
		method.MethodID = fmt.Sprintf("fixture.connector/m%d", index)
		tooMany.Methods[index] = method
	}
	tooLargeSchema := validAgentStatus(room.clock.Now())
	tooLargeSchema.Methods[0].ArgumentsSchema = json.RawMessage(`{"description":"` + strings.Repeat("x", maxAgentSchemaBytes) + `"}`)
	tooLargeDocument := validAgentStatus(room.clock.Now())
	tooLargeDocument.Methods = make([]AgentMethod, maxAgentMethods)
	for index := range tooLargeDocument.Methods {
		method := validAgentStatus(room.clock.Now()).Methods[0]
		method.MethodID = fmt.Sprintf("fixture.connector/large%d", index)
		method.ArgumentsSchema = json.RawMessage(`{"description":"` + strings.Repeat("x", 2500) + `"}`)
		tooLargeDocument.Methods[index] = method
	}
	badReason := validAgentStatus(room.clock.Now())
	badReason.Availability.ReasonCode = "Not Safe"
	badAvailability := validAgentStatus(room.clock.Now())
	badAvailability.Availability.State = "busy"
	badWork := validAgentStatus(room.clock.Now())
	badWork.WorkState = "blocked"
	missingEvidence := validAgentStatus(room.clock.Now())
	missingEvidence.Availability.EvidenceAt = time.Time{}
	missingMethods := validAgentStatus(room.clock.Now())
	missingMethods.Methods = nil
	badLabel := validAgentStatus(room.clock.Now())
	badLabel.Methods[0].DisplayLabel = ""
	badBoundary := validAgentStatus(room.clock.Now())
	badBoundary.Methods[0].SuccessBoundary = strings.Repeat("x", maxAgentDiagnosticBytes+1)
	badArgumentsMaximum := validAgentStatus(room.clock.Now())
	badArgumentsMaximum.Methods[0].MaximumArgumentsBytes = maxAgentArgumentsBytes + 1
	for index, request := range []AgentStatusRequest{
		tooMany, tooLargeSchema, tooLargeDocument, badReason, badAvailability, badWork,
		missingEvidence, missingMethods, badLabel, badBoundary, badArgumentsMaximum,
	} {
		if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("bound case %d = %v", index, err)
		}
	}
}
