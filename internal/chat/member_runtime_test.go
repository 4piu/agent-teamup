package chat

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/session"
)

func TestMemberRuntimeRetainsHistoryUntilNewSessionPublishes(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "runtime-history")
	human, err := room.repo.GetMember(room.ctx, room.boot.Human.ID)
	if err != nil || human.Presence != "online" || human.Activity != nil {
		t.Fatalf("human = %#v, %v", human, err)
	}
	initial, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || initial.Presence != "online" || !reflect.DeepEqual(initial.Activity, &MemberActivity{Status: "unknown"}) {
		t.Fatalf("unobserved agent = %#v, %v", initial, err)
	}
	observed := room.clock.Now()
	retry := observed.Add(time.Hour)
	request := AgentStatusRequest{Status: "waiting", ObservedAt: &observed,
		Reason: &Reason{Code: "human_answer", Summary: "Waiting for an answer.", RetryAt: &retry}}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
	room.clock.Advance(time.Second)
	if _, err := room.repo.CloseSession(room.ctx, agent.Issued.Handle); err != nil {
		t.Fatal(err)
	}
	offline, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || offline.Presence != "offline" || offline.Activity == nil || !offline.Activity.Historical ||
		offline.Activity.Status != "waiting" || !offline.Activity.ObservedAt.Equal(observed) ||
		!reflect.DeepEqual(offline.Activity.Reason, request.Reason) || offline.LastOnlineAt.IsZero() {
		t.Fatalf("offline history = %#v, %v", offline, err)
	}
	replacement := mustAttachAgent(t, room, "runtime-history")
	current, err := room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || current.Presence != "online" || !reflect.DeepEqual(current.Activity, offline.Activity) {
		t.Fatalf("history before first new publication = %#v, %v", current, err)
	}
	// Bootstrap has no native observation yet. It must neither erase the
	// earlier session's evidence nor relabel it as current.
	if _, err := room.repo.PublishAgentStatus(room.ctx, replacement.Issued.Handle, AgentStatusRequest{Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	current, err = room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || !reflect.DeepEqual(current.Activity, offline.Activity) || currentAgentStatus(t, room, agent.Member.ID) != nil {
		t.Fatalf("bootstrap unknown replaced or rebound history: %#v, %v", current, err)
	}
	// A new session's first observation wins even when older than the old
	// session's last observation; ordering is scoped to a session.
	earlier := observed.Add(-time.Hour)
	if _, err := room.repo.PublishAgentStatus(room.ctx, replacement.Issued.Handle, validAgentStatus(earlier)); err != nil {
		t.Fatal(err)
	}
	current, err = room.repo.GetMember(room.ctx, agent.Member.ID)
	if err != nil || current.Activity == nil || current.Activity.Historical || current.Activity.Status != "idle" ||
		!current.Activity.ObservedAt.Equal(earlier) || current.Activity.Reason != nil {
		t.Fatalf("new-session observation = %#v, %v", current, err)
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); !errors.Is(err, session.ErrSessionClosed) {
		t.Fatalf("old session published = %v", err)
	}
	if _, err := dismissMember(room, room.actor, agent.Member.ID); err != nil {
		t.Fatal(err)
	}
	if member, err := room.repo.GetMember(room.ctx, agent.Member.ID); err != nil || member.Activity != nil {
		t.Fatalf("dismissed history = %#v, %v", member, err)
	}
	if room.repo.live.statuses[agent.Member.ID] != nil {
		t.Fatal("dismissal retained the observation bytes")
	}
}

func TestMemberRuntimePublicationOrderingAndLoss(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "runtime-order")
	observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
	if err != nil {
		t.Fatal(err)
	}
	defer room.repo.UnregisterLive(observer)
	initial, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, AgentStatusRequest{Status: "unknown"})
	if err != nil || initial.Status != "unknown" || initial.ObservedAt != nil {
		t.Fatalf("unknown before any dated evidence = %#v, %v", initial, err)
	}
	latest := room.clock.Now()
	stored, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, validAgentStatus(latest))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = room.repo.DrainLive(observer)
	room.clock.Advance(time.Second)
	for _, at := range []time.Time{latest.Add(-time.Second), latest} {
		request := validAgentStatus(at)
		request.Status = "busy"
		request.NativeSupport = NativeSupport{Steer: true}
		got, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request)
		if err != nil || !reflect.DeepEqual(got, stored) {
			t.Fatalf("stale publication = %#v, %v; stored %#v", got, err, stored)
		}
		if events, err := room.repo.DrainLive(observer); err != nil || len(events) != 0 {
			t.Fatalf("stale publication emitted: %#v, %v", events, err)
		}
	}
	// A null-time loss retains the dated publication and emits nothing.
	lost, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, AgentStatusRequest{Status: "unknown"})
	if err != nil || !reflect.DeepEqual(lost, stored) {
		t.Fatalf("loss = %#v, %v", lost, err)
	}
	if events, err := room.repo.DrainLive(observer); err != nil || len(events) != 0 {
		t.Fatalf("loss events: %#v, %v", events, err)
	}
	older := latest.Add(-time.Hour)
	got, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, validAgentStatus(older))
	if err != nil || !reflect.DeepEqual(got, stored) {
		t.Fatalf("dated publication after null = %#v, %v", got, err)
	}
	// A definite dated failure is an observation, not missing evidence.
	later := room.clock.Now()
	failure := AgentStatusRequest{Status: "unknown", ObservedAt: &later,
		Reason: &Reason{Code: "unknown_failure", Summary: "Native turn failed."}}
	got, err = room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, failure)
	if err != nil || got.Status != "unknown" || !got.ObservedAt.Equal(later) || !reflect.DeepEqual(got.Reason, failure.Reason) {
		t.Fatalf("dated failure did not replace evidence: %#v, %v", got, err)
	}
}

func TestMemberRuntimeWaitingValidation(t *testing.T) {
	now := testEpoch
	zero, future := time.Time{}, now.Add(DefaultAgentEvidenceSkew+time.Nanosecond)
	config := LiveConfig{EvidenceFutureSkew: DefaultAgentEvidenceSkew}
	for _, tc := range []struct {
		name   string
		at     *time.Time
		reason *Reason
		valid  bool
	}{
		{"valid", &now, &Reason{Code: "human_answer", Summary: "Answer needed."}, true},
		{"missing_reason", &now, nil, false},
		{"missing_time", nil, &Reason{Code: "human_answer", Summary: "Answer needed."}, false},
		{"zero_time", &zero, &Reason{Code: "human_answer", Summary: "Answer needed."}, false},
		{"future", &future, &Reason{Code: "human_answer", Summary: "Answer needed."}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := prepareAgentStatus("agent", AgentStatusRequest{Status: "waiting", ObservedAt: tc.at, Reason: tc.reason}, now, config)
			if tc.valid {
				if err != nil || got.status.Status != "waiting" {
					t.Fatalf("waiting = %#v, %v", got, err)
				}
			} else if !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("validation = %v", err)
			}
		})
	}
	for _, status := range []string{"unknown", "unavailable"} {
		for _, at := range []*time.Time{nil, &zero} {
			got, err := prepareAgentStatus("agent", AgentStatusRequest{Status: status, ObservedAt: at, Reason: &Reason{Code: "lost", Summary: "Lost evidence."}}, now, config)
			if err != nil {
				t.Fatal(err)
			}
			if at == nil && (got.status.Status != "unknown" || got.status.Reason != nil || got.status.ObservedAt != nil) {
				t.Fatalf("null normalization = %#v", got)
			}
			if at != nil && (got.status.Status != status || got.status.ObservedAt == nil || !got.status.ObservedAt.IsZero()) {
				t.Fatalf("dated zero changed = %#v", got)
			}
		}
	}
}

func newRuntimeHub(t *testing.T) *liveHub {
	t.Helper()
	hub, err := newLiveHub(&testClock{now: testEpoch}, LiveConfig{})
	if err != nil {
		t.Fatal(err)
	}
	return hub
}

func publishRuntimeHub(t *testing.T, hub *liveHub, id string, at *time.Time) {
	t.Helper()
	hub.replaceMember(id, true, "session-"+id, true, Member{ID: id, Kind: MemberAgent, Membership: MemberActive})
	request := AgentStatusRequest{Status: "unknown", ObservedAt: at}
	if at != nil {
		request.Status = "idle"
	}
	prepared, err := prepareAgentStatus(id, request, testEpoch, hub.config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.publishStatus(id, "session-"+id, prepared); err != nil {
		t.Fatal(err)
	}
}

func TestMemberRuntimeHistoryEvictionOrderAndProjection(t *testing.T) {
	hub := newRuntimeHub(t)
	older, newer := testEpoch.Add(-time.Hour), testEpoch
	// Deliberately insert in the opposite order to timestamp/ID ordering.
	for _, item := range []struct {
		id string
		at *time.Time
	}{
		{"hist-z", &newer}, {"hist-c", &older}, {"hist-b", &older}, {"hist-a", nil},
	} {
		publishRuntimeHub(t, hub, item.id, item.at)
		hub.replaceMember(item.id, false, "", true)
	}
	publishRuntimeHub(t, hub, "current", &newer)
	publishRuntimeHub(t, hub, "target", &newer)
	stream, err := hub.register("observer", -1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.unregister(stream)
	for _, want := range []string{"hist-a", "hist-b", "hist-c", "hist-z"} {
		// Shrinking this test budget by exactly the next historical record
		// forces one eviction, while the current records remain protected.
		hub.config.MaxStatusBytes = hub.statusBytes - len(hub.statuses[want].canonical)
		at := newer.Add(time.Nanosecond)
		prepared, err := prepareAgentStatus("target", validAgentStatus(at), testEpoch, hub.config)
		if err != nil {
			t.Fatal(err)
		}
		// The fixture's initial support is empty; use the same body size.
		prepared.status.NativeSupport = NativeSupport{}
		prepared.canonical, _ = json.Marshal(prepared.status)
		// The timestamp may grow by fractional digits; allow precisely that delta.
		hub.config.MaxStatusBytes += len(prepared.canonical) - len(hub.statuses["target"].canonical)
		if _, err := hub.publishStatus("target", "session-target", prepared); err != nil {
			t.Fatal(err)
		}
		if hub.statuses[want] != nil || hub.statuses["current"] == nil {
			t.Fatalf("eviction wanted %s: %#v", want, hub.statuses)
		}
		events, err := hub.drain(stream)
		if err != nil || len(events) != 2 || events[0].Member.MemberID != want || events[0].Member.Member.Activity != nil {
			t.Fatalf("eviction events = %#v, %v", events, err)
		}
		for _, member := range hub.snapshot().Members {
			if member.MemberID == want && member.Member.Activity != nil {
				t.Fatalf("snapshot retained %s", want)
			}
		}
		newer = at
	}
}

func TestMemberRuntimeRefusedPublicationDoesNotEvictHistory(t *testing.T) {
	hub := newRuntimeHub(t)
	at := testEpoch
	publishRuntimeHub(t, hub, "history", &at)
	hub.replaceMember("history", false, "", true)
	publishRuntimeHub(t, hub, "current", &at)
	publishRuntimeHub(t, hub, "target", &at)
	beforeBytes := hub.statusBytes
	before := append([]byte(nil), hub.statuses["target"].canonical...)
	stream, err := hub.register("observer", -1, false)
	if err != nil {
		t.Fatal(err)
	}
	defer hub.unregister(stream)
	hub.config.MaxStatusBytes = 1
	request := validAgentStatus(at.Add(time.Nanosecond))
	prepared, err := prepareAgentStatus("target", request, testEpoch, hub.config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.publishStatus("target", "session-target", prepared); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("refusal = %v", err)
	}
	if hub.statusBytes != beforeBytes || hub.statuses["history"] == nil || string(hub.statuses["target"].canonical) != string(before) {
		t.Fatal("refusal mutated current/history or accounting")
	}
	if events, err := hub.drain(stream); err != nil || len(events) != 0 {
		t.Fatalf("refusal emitted = %#v, %v", events, err)
	}
}

func TestMemberRuntimeEvictionIsConsistentOnEveryMemberSurface(t *testing.T) {
	for _, online := range []bool{false, true} {
		t.Run(map[bool]string{false: "offline", true: "replacement_session"}[online], func(t *testing.T) {
			room := newRoomFixture(t)
			history := mustAttachAgent(t, room, "eviction-history")
			if _, err := room.repo.PublishAgentStatus(room.ctx, history.Issued.Handle, validAgentStatus(room.clock.Now())); err != nil {
				t.Fatal(err)
			}
			if _, err := room.repo.CloseSession(room.ctx, history.Issued.Handle); err != nil {
				t.Fatal(err)
			}
			if online {
				mustAttachAgent(t, room, "eviction-history")
			}
			target := mustAttachAgent(t, room, "eviction-target")
			observer, _, err := room.repo.RegisterLive(room.ctx, room.operator.Handle)
			if err != nil {
				t.Fatal(err)
			}
			defer room.repo.UnregisterLive(observer)
			request := validAgentStatus(room.clock.Now())
			prepared, err := prepareAgentStatus(target.Member.ID, request, room.clock.Now(), room.repo.live.config)
			if err != nil {
				t.Fatal(err)
			}
			room.repo.live.mu.Lock()
			room.repo.live.config.MaxStatusBytes = len(prepared.canonical)
			room.repo.live.mu.Unlock()
			if _, err := room.repo.PublishAgentStatus(room.ctx, target.Issued.Handle, request); err != nil {
				t.Fatal(err)
			}
			check := func(name string, member Member) {
				t.Helper()
				var want *MemberActivity
				presence := "offline"
				if online {
					want = &MemberActivity{Status: "unknown"}
					presence = "online"
				}
				if member.Presence != presence || !reflect.DeepEqual(member.Activity, want) {
					t.Fatalf("%s after eviction = %#v", name, member)
				}
			}
			member, err := room.repo.GetMember(room.ctx, history.Member.ID)
			if err != nil {
				t.Fatal(err)
			}
			check("get", member)
			members, err := room.repo.ListMembers(room.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range members {
				if member.ID == history.Member.ID {
					check("list", member)
				}
			}
			durable, err := room.repo.ReadDurableSnapshot(room.ctx, EventViewer{})
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range durable.Members {
				if member.ID == history.Member.ID {
					check("durable snapshot", member)
				}
			}
			events, err := room.repo.DrainLive(observer)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, event := range events {
				if event.Member != nil && event.Member.MemberID == history.Member.ID {
					found = true
					check("live event", event.Member.Member)
				}
			}
			if !found {
				t.Fatal("eviction did not emit live.member")
			}
			capture, err := room.repo.CaptureLive(room.ctx, observer)
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range capture.Members {
				if member.MemberID == history.Member.ID {
					check("capture", member.Member)
				}
			}
		})
	}
}

func TestMemberRuntimeProjectionOwnsObservationPointers(t *testing.T) {
	hub := newRuntimeHub(t)
	id := "agent"
	publishRuntimeHub(t, hub, id, nil)
	at := testEpoch
	request := AgentStatusRequest{Status: "waiting", ObservedAt: &at, Reason: &Reason{Code: "answer", Summary: "Answer needed.", RetryAt: &at}}
	prepared, err := prepareAgentStatus(id, request, testEpoch, hub.config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.publishStatus(id, "session-agent", prepared); err != nil {
		t.Fatal(err)
	}
	snapshot := hub.snapshot()
	a := snapshot.Members[0].Member.Activity
	a.Reason.Summary = "mutated"
	*a.ObservedAt = at.Add(time.Hour)
	*a.Reason.RetryAt = at.Add(time.Hour)
	fresh := hub.snapshot().Members[0].Member.Activity
	if fresh.Reason.Summary != "Answer needed." || !fresh.ObservedAt.Equal(at) || !fresh.Reason.RetryAt.Equal(at) {
		t.Fatalf("aliased observation = %#v", fresh)
	}
	hub.allOffline()
	if history := hub.snapshot().Members[0].Member.Activity; history == nil || !history.Historical {
		t.Fatalf("shutdown history = %#v", history)
	}
	restarted := newRuntimeHub(t)
	restarted.replaceMember(id, false, "", true, Member{ID: id, Kind: MemberAgent, Membership: MemberActive})
	if activity := restarted.snapshot().Members[0].Member.Activity; activity != nil {
		t.Fatalf("restart retained activity = %#v", activity)
	}
}
