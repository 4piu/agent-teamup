package chat

import (
	"errors"
	"testing"
)

func TestSeenThroughScopeAndAtomicity(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "through-agent")
	actor := ActorFromSession(agent.Issued.Session)
	other, err := room.repo.CreateChannel(room.ctx, room.actor, "through-other", "through-other", "")
	if err != nil {
		t.Fatal(err)
	}
	send := func(key, channel string) Message {
		req := basicMessageRequest(room, key, []string{agent.Member.ID})
		req.ChannelID = channel
		return mustSend(t, room, req).Message
	}
	first := send("through-first", room.boot.Global.ID)
	send("through-other-msg", other.ID)
	seen := send("through-already-seen", room.boot.Global.ID)
	if _, err := room.repo.MarkInboxSeen(room.ctx, actor, agent.Member.ID, []string{seen.ID}); err != nil {
		t.Fatal(err)
	}
	summary, err := room.repo.UnreadSummary(room.ctx, agent.Member.ID)
	if err != nil {
		t.Fatal(err)
	}
	later := send("through-later", room.boot.Global.ID)
	if _, err := room.repo.MarkInboxSeenThrough(room.ctx, room.actor, agent.Member.ID, summary.ThroughSequence, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("wrong member: %v", err)
	}
	if _, err := room.repo.MarkInboxSeenThrough(room.ctx, actor, agent.Member.ID, -1, ""); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("negative: %v", err)
	}
	if _, err := room.store.DB().Exec(`CREATE TRIGGER fail_through_event BEFORE INSERT ON durable_events WHEN NEW.event_type='message.read_state.updated' BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := room.repo.MarkInboxSeenThrough(room.ctx, actor, agent.Member.ID, summary.ThroughSequence, ""); err == nil {
		t.Fatal("accepted without events")
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id=? AND seen_at_us IS NULL", 1, first.ID)
	if _, err := room.store.DB().Exec("DROP TRIGGER fail_through_event"); err != nil {
		t.Fatal(err)
	}
	before := 0
	if err := room.store.DB().QueryRow("SELECT count(*) FROM durable_events WHERE event_type='message.read_state.updated'").Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		channel string
		want    int64
	}{{room.boot.Global.ID, 1}, {room.boot.Global.ID, 0}, {"", 1}, {"", 0}} {
		n, err := room.repo.MarkInboxSeenThrough(room.ctx, actor, agent.Member.ID, summary.ThroughSequence, tc.channel)
		if err != nil || n != tc.want {
			t.Fatalf("channel %q: %d %v", tc.channel, n, err)
		}
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM durable_events WHERE event_type='message.read_state.updated'", before+2)
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id=? AND seen_at_us IS NULL", 1, later.ID)
}

func TestSeenThroughExcludesUnreadableChannels(t *testing.T) {
	for _, kind := range []string{"deleted", "private"} {
		t.Run(kind, func(t *testing.T) {
			room := newRoomFixture(t)
			agent := mustAttachAgent(t, room, "through-hidden")
			channel, err := room.repo.CreateChannel(room.ctx, room.actor, "hidden-channel", "hidden-channel", "")
			if err != nil {
				t.Fatal(err)
			}
			req := basicMessageRequest(room, "hidden-msg", []string{agent.Member.ID})
			req.ChannelID = channel.ID
			msg := mustSend(t, room, req).Message
			if kind == "deleted" {
				_, err = room.store.DB().Exec(`INSERT INTO channel_deletions(channel_id,started_at_us) VALUES(?,?)`, msg.ChannelID, room.repo.now().UnixMicro())
			} else {
				// Model a stale receipt after the channel becomes private to somebody else.
				_, err = room.store.DB().Exec(`UPDATE channels SET kind='private_mail',private_member_id=? WHERE channel_id=?`, room.boot.Human.ID, msg.ChannelID)
			}
			if err != nil {
				t.Fatal(err)
			}
			actor := ActorFromSession(agent.Issued.Session)
			if _, err := room.repo.MarkInboxSeenThrough(room.ctx, actor, agent.Member.ID, msg.AcceptedSequence, msg.ChannelID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("hidden channel: %v", err)
			}
			n, err := room.repo.MarkInboxSeenThrough(room.ctx, actor, agent.Member.ID, msg.AcceptedSequence, "")
			if err != nil || n != 0 {
				t.Fatalf("hidden receipts: %d %v", n, err)
			}
			assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id=? AND seen_at_us IS NULL", 1, msg.ID)
		})
	}
}

func TestSeenThroughPreservesOtherRecipients(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "through-recipient")
	other := mustAttachAgent(t, room, "through-other-recipient")
	msg := mustSend(t, room, basicMessageRequest(room, "through-shared", []string{agent.Member.ID, other.Member.ID})).Message
	n, err := room.repo.MarkInboxSeenThrough(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, msg.AcceptedSequence, "")
	if err != nil || n != 1 {
		t.Fatalf("mark: %d %v", n, err)
	}
	assertCountArgs(t, room.store.DB(), "SELECT count(*) FROM message_receipts WHERE message_id=? AND member_id=? AND seen_at_us IS NULL", 1, msg.ID, other.Member.ID)
	var payload string
	if err := room.store.DB().QueryRow(`SELECT affected_entity_id FROM durable_events WHERE event_type='message.read_state.updated' ORDER BY sequence DESC LIMIT 1`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if payload != msg.ID {
		t.Fatalf("read-state event names %s, want %s", payload, msg.ID)
	}
}
