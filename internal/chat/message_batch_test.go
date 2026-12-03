package chat

import (
	"errors"
	"testing"
)

func TestBatchGetMessagesUsesOneReadSnapshot(t *testing.T) {
	room := newRoomFixture(t)
	recipients := []string{room.boot.Human.ID}
	first := mustSend(t, room, basicMessageRequest(room, "batch-first", recipients)).Message.ID
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "batch-channel", "batch-deleting", "")
	if err != nil {
		t.Fatal(err)
	}
	request := basicMessageRequest(room, "batch-second", recipients)
	request.ChannelID = channel.ID
	second := mustSend(t, room, request).Message.ID

	// Commit the channel's hiding marker after the batch has read the first
	// envelope, but before it checks visibility of the second message.
	room.repo.messageReadAfterEnvelope = func() {
		room.repo.messageReadAfterEnvelope = nil
		if _, err := room.store.DB().ExecContext(room.ctx, "INSERT INTO channel_deletions(channel_id,started_at_us) VALUES(?,1)", channel.ID); err != nil {
			t.Fatal(err)
		}
	}
	viewer := EventViewer{Kind: ViewerPerson, MemberID: room.boot.Human.ID}
	messages, missing, err := room.repo.BatchGetMessagesFor(room.ctx, viewer, []string{first, second})
	if err != nil || len(messages) != 2 || messages[0].ID != first || messages[1].ID != second || len(missing) != 0 {
		t.Fatalf("batch = %v, missing = %v, error = %v", messages, missing, err)
	}
	if _, err := room.repo.GetMessageFor(room.ctx, viewer, second); !errors.Is(err, ErrNotFound) {
		t.Fatalf("fresh read after deletion = %v, want ErrNotFound", err)
	}
}
