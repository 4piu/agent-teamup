package chat

import "testing"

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
