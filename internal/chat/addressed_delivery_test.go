package chat

import (
	"reflect"
	"testing"
)

// C-28b: addressing, rather than channel membership, selects delivery mail.
func TestAddressedDeliverySelectionWithoutMembership(t *testing.T) {
	for _, left := range []bool{false, true} {
		name := "never-joined"
		if left {
			name = "left"
		}
		t.Run(name, func(t *testing.T) {
			room := newRoomFixture(t)
			recipient := mustAttachAgent(t, room, "recipient")
			other := mustAttachAgent(t, room, "other")
			channel, err := room.repo.CreateChannel(room.ctx, room.actor, name, name, "")
			if err != nil {
				t.Fatal(err)
			}
			setMembers := func(members []string) {
				t.Helper()
				current, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, current.Revision, members); err != nil {
					t.Fatal(err)
				}
			}
			if left {
				setMembers([]string{recipient.Member.ID})
			}
			send := func(key, priority, target string, actor Actor) Message {
				t.Helper()
				req := basicMessageRequest(room, key, []string{target})
				req.ChannelID, req.Priority = channel.ID, priority
				result, err := room.repo.SendMessage(room.ctx, actor, req)
				if err != nil {
					t.Fatal(err)
				}
				return result.Message
			}
			first := send("old-addressed", "urgent", recipient.Member.ID, room.actor)
			if left {
				setMembers([]string{})
			}
			second := send("new-addressed", "low", recipient.Member.ID, room.actor)
			send("unaddressed", "normal", other.Member.ID, room.actor)
			send("own", "normal", recipient.Member.ID, ActorFromSession(recipient.Issued.Session))
			viewer := EventViewer{MemberID: recipient.Member.ID, Kind: ViewerAgent}
			filter := MemberMessageFilter{Viewer: viewer, MemberID: recipient.Member.ID, Limit: 1}
			page, err := room.repo.ListMemberMessages(room.ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Messages) != 1 || page.Messages[0].ID != first.ID || !page.HasMore {
				t.Errorf("first page=%+v", page)
			}
			filter.AfterSequence = first.AcceptedSequence
			page, err = room.repo.ListMemberMessages(room.ctx, filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Messages) != 1 || page.Messages[0].ID != second.ID || page.HasMore {
				t.Errorf("next page=%+v", page)
			}
			summary, err := room.repo.SummarizeMemberMessages(room.ctx, recipient.Member.ID, 0)
			if err != nil {
				t.Fatal(err)
			}
			if summary.Count != 2 || summary.Urgent.Count != 1 || summary.Low.Count != 1 || summary.Normal.Count != 0 || summary.Normal.OldestSentAt != nil || summary.ThroughSequence != second.AcceptedSequence || summary.Urgent.OldestSentAt == nil || !summary.Urgent.OldestSentAt.Equal(first.CreatedAt) {
				t.Errorf("summary=%+v", summary)
			}
			if _, err = room.repo.MarkInboxSeen(room.ctx, ActorFromSession(recipient.Issued.Session), recipient.Member.ID, []string{first.ID, second.ID}); err != nil {
				t.Fatal(err)
			}
			after, err := room.repo.SummarizeMemberMessages(room.ctx, recipient.Member.ID, 0)
			if err != nil || !reflect.DeepEqual(summary, after) {
				t.Errorf("Seen changed summary: %+v %v", after, err)
			}
			current, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = room.repo.ArchiveChannel(room.ctx, room.actor, channel.ID, current.Revision); err != nil {
				t.Fatal(err)
			}
			page, err = room.repo.ListMemberMessages(room.ctx, filter)
			if err != nil || len(page.Messages) != 0 {
				t.Errorf("archived page=%+v %v", page, err)
			}
			after, err = room.repo.SummarizeMemberMessages(room.ctx, recipient.Member.ID, 0)
			if err != nil || after.Count != 0 {
				t.Errorf("archived summary=%+v %v", after, err)
			}
		})
	}
}

// C-28: addressed message/Seen replay survives never joining and leaving.
func TestAddressedDeliveryStreamWithoutMembership(t *testing.T) {
	room := newRoomFixture(t)
	recipient := mustAttachAgent(t, room, "stream-recipient")
	other := mustAttachAgent(t, room, "stream-other")
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "addressed-stream", "addressed-stream", "")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, target := range []string{recipient.Member.ID, other.Member.ID} {
		req := basicMessageRequest(room, "stream-"+target, []string{target})
		req.ChannelID = channel.ID
		ids = append(ids, mustSend(t, room, req).Message.ID)
	}
	for i, member := range []struct {
		id    string
		actor Actor
	}{{recipient.Member.ID, ActorFromSession(recipient.Issued.Session)}, {other.Member.ID, ActorFromSession(other.Issued.Session)}} {
		if _, err := room.repo.MarkInboxSeen(room.ctx, member.actor, member.id, []string{ids[i]}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(stage string, unaddressed bool) {
		t.Helper()
		page, err := room.repo.ListPublicEvents(room.ctx, EventViewer{MemberID: recipient.Member.ID, Kind: ViewerAgent}, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		found := map[string]map[string]bool{ids[0]: {}, ids[1]: {}}
		for _, event := range page.Events {
			if kinds, ok := found[event.ResourceID]; ok {
				kinds[event.EventType] = true
			}
		}
		for i, id := range ids {
			want := i == 0 || unaddressed
			for _, kind := range []string{"message.accepted", "message.read_state.updated"} {
				if found[id][kind] != want {
					t.Errorf("%s: %s for %s visible=%v want=%v", stage, kind, id, found[id][kind], want)
				}
			}
		}
	}
	check("never joined", false)
	for _, joined := range []bool{true, false} {
		current, err := room.repo.GetChannel(room.ctx, EventViewer{}, channel.ID)
		if err != nil {
			t.Fatal(err)
		}
		members := []string{}
		if joined {
			members = append(members, recipient.Member.ID)
		}
		if _, err = room.repo.SetChannelCohort(room.ctx, room.actor, channel.ID, current.Revision, members); err != nil {
			t.Fatal(err)
		}
		check("membership changed", joined)
	}
}
