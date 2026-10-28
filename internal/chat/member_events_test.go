package chat

import (
	"errors"
	"sync"
	"testing"
)

const (
	memberTargetA = "mem_00000000000000000000000000"
	memberTargetB = "mem_00000000000000000000000004"
)

func configEventTargets(t *testing.T, room *roomFixture, viewer EventViewer) map[string]string {
	t.Helper()
	page, err := room.repo.ListPublicEvents(room.ctx, viewer, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, event := range page.Events {
		if event.EventType == "config.changed" {
			out[event.TargetMemberID+"|"+event.TargetServiceID] = ""
		}
	}
	return out
}

func TestConfigChangedAddressesEachMemberWithItsOwnRevision(t *testing.T) {
	room := newRoomFixture(t)
	err := room.repo.AppendConfigChanged(room.ctx, "folderrev001", []string{"settings"}, nil,
		[]MemberRevision{{ID: memberTargetA, Revision: "aaaaaaaaaaaa", Sections: []string{"settings"}}, {ID: memberTargetB, Revision: "bbbbbbbbbbbb", Sections: []string{"settings"}}})
	if err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed'", 3)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_member_id=? AND json_extract(payload_json,'$.revision')='aaaaaaaaaaaa'", 1, memberTargetA)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_member_id=? AND json_extract(payload_json,'$.revision')='bbbbbbbbbbbb'", 1, memberTargetB)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_member_id IS NULL AND json_extract(payload_json,'$.revision')='folderrev001'", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM mailbox_entries", 0)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE target_member_id=? AND json_extract(payload_json,'$.sections[0]')='settings' AND json_extract(payload_json,'$.member_id') IS NULL", 1, memberTargetA)
}

// An override-only change is for that member alone: no room-wide event.
func TestAnOverrideOnlyChangeHasNoRoomWideEvent(t *testing.T) {
	room := newRoomFixture(t)
	if err := room.repo.AppendConfigChanged(room.ctx, "folderrev001", nil, nil, []MemberRevision{{ID: memberTargetA, Revision: "aaaaaaaaaaaa", Sections: []string{"settings"}}}); err != nil {
		t.Fatal(err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed'", 1)
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed' AND target_member_id IS NULL", 0)
}

func TestConfigChangedRefusesAMemberTargetThatIsNotAMemberID(t *testing.T) {
	room := newRoomFixture(t)
	err := room.repo.AppendConfigChanged(room.ctx, "folderrev001", []string{"settings"}, nil, []MemberRevision{{ID: "svc_00000000000000000000000000", Revision: "aaaaaaaaaaaa", Sections: []string{"settings"}}})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("err = %v", err)
	}
	assertCount(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='config.changed'", 0)
}

func TestMemberAddressedEventsReachOnlyThatMember(t *testing.T) {
	room := newRoomFixture(t)
	if err := room.repo.AppendConfigChanged(room.ctx, "folderrev001", []string{"settings"}, nil,
		[]MemberRevision{{ID: memberTargetA, Revision: "aaaaaaaaaaaa", Sections: []string{"settings"}}}); err != nil {
		t.Fatal(err)
	}
	for name, test := range map[string]struct {
		viewer EventViewer
		want   []string
	}{
		"the member":  {EventViewer{MemberID: memberTargetA}, []string{memberTargetA + "|", "|"}},
		"the other":   {EventViewer{MemberID: memberTargetB}, []string{"|"}},
		"an operator": {EventViewer{}, []string{"|"}},
		"a service":   {EventViewer{Service: true}, []string{"|"}},
	} {
		got := configEventTargets(t, room, test.viewer)
		if len(got) != len(test.want) {
			t.Fatalf("%s sees %v, want %v", name, got, test.want)
		}
		for _, key := range test.want {
			if _, ok := got[key]; !ok {
				t.Fatalf("%s sees %v, want %v", name, got, test.want)
			}
		}
	}
}

func TestVisibilityPredicates(t *testing.T) {
	for _, test := range []struct {
		name    string
		target  string
		viewer  string
		member  bool
		service bool
	}{
		{"untargeted", "", memberTargetA, true, true},
		{"to the viewer", memberTargetA, memberTargetA, true, false},
		{"to another", memberTargetA, memberTargetB, false, false},
	} {
		event := PublicDurableEvent{TargetMemberID: test.target}
		if got := visibleTo(test.viewer, event); got != test.member {
			t.Errorf("%s: visibleTo = %v", test.name, got)
		}
		if got := visibleToService(event); got != test.service {
			t.Errorf("%s: visibleToService = %v", test.name, got)
		}
	}
}

// A page whose rows are all addressed to someone else is empty but still moves
// the cursor, so a reader never stalls on rows it may not see.
func TestFilteredPageStillAdvancesTheCursor(t *testing.T) {
	room := newRoomFixture(t)
	start, err := room.repo.ListPublicEvents(room.ctx, EventViewer{MemberID: memberTargetB}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if err := room.repo.AppendConfigChanged(room.ctx, "folderrev001", nil, nil, []MemberRevision{{ID: memberTargetA, Revision: "aaaaaaaaaaaa", Sections: []string{"settings"}}}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{MemberID: memberTargetB}, start.ThroughSequence, 100)
	if err != nil {
		t.Fatal(err)
	}
	visible := 0
	for _, event := range page.Events {
		if event.TargetMemberID != "" {
			t.Fatalf("B saw an event addressed to %s", event.TargetMemberID)
		}
		visible++
	}
	if page.ThroughSequence != start.ThroughSequence+100 {
		t.Fatalf("cursor moved %d, want 100 (%d visible)", page.ThroughSequence-start.ThroughSequence, visible)
	}
}

type dismissedRecorder struct {
	mu  sync.Mutex
	ids []string
}

func (d *dismissedRecorder) add(id string) { d.mu.Lock(); d.ids = append(d.ids, id); d.mu.Unlock() }

func TestOnMemberDismissedFiresOncePerKindAfterTheLockIsReleased(t *testing.T) {
	recorder := &dismissedRecorder{}
	var room *roomFixture
	reentered := make(chan error, 4)
	room = newRoomFixtureWithConfig(t, Config{OnMemberDismissed: func(id string) {
		recorder.add(id)
		// The runtime's callback reloads configuration, which appends an event.
		reentered <- room.repo.AppendConfigChanged(room.ctx, "folderrev001", nil, nil, nil)
	}})
	dismissed := mustAttachAgent(t, room, "hook-dismiss")
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(dismissed.Member, "hook-dismiss", false)); err != nil {
		t.Fatal(err)
	}
	if err := <-reentered; err != nil {
		t.Fatalf("callback could not append: %v", err)
	}
	left := mustAttachAgent(t, room, "hook-leave")
	if _, err := room.repo.LeaveRoom(room.ctx, ActorFromSession(left.Issued.Session), "hook-leave"); err != nil {
		t.Fatal(err)
	}
	if err := <-reentered; err != nil {
		t.Fatalf("callback could not append: %v", err)
	}
	if len(recorder.ids) != 2 || recorder.ids[0] != dismissed.Member.ID || recorder.ids[1] != left.Member.ID {
		t.Fatalf("callback ids = %v", recorder.ids)
	}
}

func TestOnMemberDismissedNeverFiresForARolledBackDismissal(t *testing.T) {
	recorder := &dismissedRecorder{}
	room := newRoomFixtureWithConfig(t, Config{OnMemberDismissed: recorder.add})
	agent, _ := attachManagedForDismissal(t, room, "hook-fail")
	stale := dismissRequest(agent.Member, "stale", false)
	stale.ExpectedRevision++
	if _, err := room.repo.DismissMember(room.ctx, room.actor, stale); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale dismiss = %v", err)
	}
	injected := errors.New("injected")
	room.repo.cutoffFault = func(at string) error {
		if at == cutoffSteps[0] {
			return injected
		}
		return nil
	}
	if _, err := room.repo.DismissMember(room.ctx, room.actor, dismissRequest(agent.Member, "fault", false)); !errors.Is(err, injected) {
		t.Fatalf("faulted dismiss = %v", err)
	}
	if len(recorder.ids) != 0 {
		t.Fatalf("callback fired for a dismissal that did not commit: %v", recorder.ids)
	}
}
