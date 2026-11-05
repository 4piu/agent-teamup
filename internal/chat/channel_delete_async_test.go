package chat

import (
	"errors"
	"testing"
)

// The marker is the commit point: these checks deliberately retain all rows,
// so a fast purge cannot hide a missing visibility predicate.
func TestDeletingChannelVisibility(t *testing.T) {
	room := newRoomFixture(t)
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "async-channel", "async-delete", "")
	if err != nil {
		t.Fatal(err)
	}
	agent := mustAttachAgent(t, room, "async-reader")
	request := basicMessageRequest(room, "async-message", []string{agent.Member.ID})
	request.ChannelID = channel.ID
	request.ContentText = "uniquedeletionneedle"
	request.Attachments = []StagedAttachment{stage(t, room, "delete.txt", []byte("bytes"))}
	sent := mustSend(t, room, request)
	// Declaring the future table here lets this regression fail behaviorally on
	// the predecessor rather than fail to compile or stop at a missing table.
	if _, err := room.store.DB().Exec(`CREATE TABLE IF NOT EXISTS channel_deletions(channel_id TEXT PRIMARY KEY REFERENCES channels(channel_id),started_at_us INTEGER NOT NULL CHECK(started_at_us>=0)) STRICT;
 INSERT INTO channel_deletions VALUES(?,1)`, channel.ID); err != nil {
		t.Fatal(err)
	}
	viewer := EventViewer{MemberID: agent.Member.ID, Kind: ViewerAgent}
	t.Run("channel", func(t *testing.T) {
		if _, err := room.repo.GetChannel(room.ctx, viewer, channel.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("channel: %v", err)
		}
	})
	t.Run("list", func(t *testing.T) {
		xs, err := room.repo.ListChannels(room.ctx, viewer)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range xs {
			if x.ID == channel.ID {
				t.Fatal("deleting channel listed")
			}
		}
	})
	t.Run("message", func(t *testing.T) {
		if _, err := room.repo.GetMessageFor(room.ctx, viewer, sent.Message.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("message: %v", err)
		}
	})
	t.Run("attachment", func(t *testing.T) {
		if _, err := room.repo.GetAttachment(room.ctx, viewer, sent.Message.Attachments[0].ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("attachment: %v", err)
		}
	})
	t.Run("history-search", func(t *testing.T) {
		page, err := room.repo.ListMessages(room.ctx, MessageFilter{Viewer: viewer, Text: "uniquedeletionneedle"})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) != 0 {
			t.Fatalf("messages=%d", len(page.Messages))
		}
	})
	t.Run("inbox", func(t *testing.T) {
		page, err := room.repo.ListInbox(room.ctx, agent.Member.ID, InboxFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Messages) != 0 || page.Counts.UnseenTotal != 0 {
			t.Fatalf("inbox=%+v", page)
		}
	})
	t.Run("summary", func(t *testing.T) {
		summary, err := room.repo.SummarizeMemberMessages(room.ctx, agent.Member.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if summary.Count != 0 {
			t.Fatalf("summary=%+v", summary)
		}
	})
	t.Run("send", func(t *testing.T) {
		request.IdempotencyKey = "async-refused"
		request.Attachments = nil
		if _, err := room.repo.SendMessage(room.ctx, room.actor, request); !errors.Is(err, ErrChannelBusy) {
			t.Fatalf("send: %v", err)
		}
	})
	t.Run("delete-again", func(t *testing.T) {
		if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); !errors.Is(err, ErrNotFound) {
			t.Fatalf("delete: %v", err)
		}
	})
}
