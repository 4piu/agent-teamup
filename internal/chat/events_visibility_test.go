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
	want := map[string]map[string]bool{}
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
		if _, err := room.repo.GetMessageFor(room.ctx, room.boot.Human.ID, id); err != nil {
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
				t.Errorf("person stream missing %s for other members' message %s", kind, id)
			}
		}
	}
}

func TestMemberEventVisibilityExcludesPrivateAndLeftChannels(t *testing.T) {
	room := newRoomFixture(t)
	a := mustAttachAgent(t, room, "event-a")
	b := mustAttachAgent(t, room, "event-b")
	hidden := mustSend(t, room, basicMessageRequest(room, "private-b", []string{b.Member.ID})).Message
	visible := mustSend(t, room, basicMessageRequest(room, "private-a", []string{a.Member.ID})).Message
	page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{MemberID: a.Member.ID}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range page.Events {
		if e.ResourceID == hidden.ID {
			t.Fatal("private message leaked")
		}
		if e.ResourceID == visible.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("visible message missing")
	}
	service, err := room.repo.ListPublicEvents(room.ctx, EventViewer{Service: true}, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	found = false
	for _, e := range service.Events {
		if e.ResourceID == hidden.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("service behavior narrowed")
	}
}
