package chat

import "testing"

func TestPersonEventVisibilityIncludesOtherMembersMessagesAndSeen(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "person-stream-a")
	b := mustAttachAgent(t, room, "person-stream-b")
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "person-stream", "person-stream", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, channel.Revision, []string{a.Member.ID, b.Member.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.UpdateInstruction(room.ctx, room.actor, channel.ID, 0, "person-readable instructions"); err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]bool{channel.ID: {"channel.instructions.updated": false}}
	var ids []string
	for _, channelID := range []string{room.boot.Global.ID, channel.ID} {
		request := basicMessageRequest(room, "person-stream-"+channelID, []string{b.Member.ID})
		request.ChannelID = channelID
		result, err := room.repo.SendMessage(room.ctx, ActorFromSession(a.Issued.Session), request)
		if err != nil {
			t.Fatal(err)
		}
		id := result.Message.ID
		// The existing person read sees channel messages between other members.
		if _, err := room.repo.GetMessageFor(room.ctx, EventViewer{MemberID: room.boot.Human.ID}, id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		want[id] = map[string]bool{"message.accepted": false, "message.read_state.updated": false}
	}
	if _, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(b.Issued.Session), b.Member.ID, ids); err != nil {
		t.Fatal(err)
	}
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{MemberID: room.boot.Human.ID}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range page.Events {
		if kinds, ok := want[event.ResourceID]; ok {
			if _, ok := kinds[event.EventType]; ok {
				kinds[event.EventType] = true
			}
		}
	}
	for id, kinds := range want {
		for kind, found := range kinds {
			if !found {
				t.Errorf("person stream missing %s for readable resource %s", kind, id)
			}
		}
	}
}

func TestMemberEventVisibilityUsesCurrentChannels(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "event-a")
	b := mustAttachAgent(t, room, "event-b")
	create := func(name string, members []string) Channel {
		t.Helper()
		channel, err := room.repo.CreateChannel(room.ctx, room.actor, name, name, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, channel.Revision, members); err != nil {
			t.Fatal(err)
		}
		return channel.Channel
	}
	current := create("event-current", []string{a.Member.ID, b.Member.ID})
	outside := create("event-outside", []string{b.Member.ID})
	send := func(channelID, key string) string {
		t.Helper()
		request := basicMessageRequest(room, key, []string{b.Member.ID})
		request.ChannelID = channelID
		return mustSend(t, room, request).Message.ID
	}
	globalID := send(room.boot.Global.ID, "unaddressed-global")
	currentID := send(current.ID, "unaddressed-current")
	outsideID := send(outside.ID, "unaddressed-outside")
	if _, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(b.Issued.Session), b.Member.ID, []string{globalID, currentID, outsideID}); err != nil {
		t.Fatal(err)
	}
	check := func(viewer EventViewer, visible, hidden []string) {
		t.Helper()
		page, err := room.repo.ListPublicEvents(room.ctx, viewer, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]map[string]bool{}
		for _, id := range visible {
			found[id] = map[string]bool{}
		}
		for _, event := range page.Events {
			for _, id := range hidden {
				if event.ResourceID == id {
					t.Errorf("event from unreadable channel leaked: %+v", event)
				}
			}
			if kinds, ok := found[event.ResourceID]; ok {
				kinds[event.EventType] = true
			}
		}
		for id, kinds := range found {
			for _, kind := range []string{"message.accepted", "message.read_state.updated"} {
				if !kinds[kind] {
					t.Errorf("viewer missing %s for channel-visible message %s", kind, id)
				}
			}
		}
	}
	check(EventViewer{MemberID: a.Member.ID}, []string{globalID, currentID}, []string{outsideID})
	updated, err := room.repo.GetChannel(room.ctx, EventViewer{}, current.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.SetChannelCohort(room.ctx, room.actor, current.ID, updated.Revision, []string{b.Member.ID}); err != nil {
		t.Fatal(err)
	}
	check(EventViewer{MemberID: a.Member.ID}, []string{globalID}, []string{currentID, outsideID})
	check(EventViewer{Kind: ViewerService}, []string{globalID, currentID, outsideID}, nil)
}
