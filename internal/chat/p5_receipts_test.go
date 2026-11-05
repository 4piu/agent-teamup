package chat

import (
	"strings"
	"testing"
	"time"
)

func TestP5SeenRemovesReceiptFromInbox(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "p5-seen")
	sent := simplifiedSend(t, room, agent.Member.ID, "p5-seen", "urgent", "")
	items, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{sent.Message.ID})
	if err != nil || len(items) != 1 || items[0].State != "seen" || items[0].SeenAt == nil {
		t.Fatalf("seen = %#v, %v", items, err)
	}
	first := *items[0].SeenAt
	room.clock.Advance(time.Second)
	again, err := room.repo.MarkInboxSeen(room.ctx, ActorFromSession(agent.Issued.Session), agent.Member.ID, []string{sent.Message.ID})
	if err != nil || !again[0].SeenAt.Equal(first) {
		t.Fatalf("repeat = %#v, %v", again, err)
	}
	page, err := room.repo.ListInbox(room.ctx, agent.Member.ID, InboxFilter{})
	if err != nil || len(page.Messages) != 0 {
		t.Fatalf("inbox = %#v, %v", page, err)
	}
}

// R-15/R-39: redact by byte offset (not characters) and remove the old FTS term.
func TestP5DeletedOriginalRedactsRetainedMailAndSearch(t *testing.T) {
	room := newRoomFixtureWithConfig(t, Config{Live: LiveConfig{AfterFunc: (&fakeLiveScheduler{}).AfterFunc}})
	recipient, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: "redaction"}, "Élodie", "")
	if err != nil {
		t.Fatal(err)
	}
	channel, err := room.repo.CreateChannel(room.ctx, room.actor, "redact-channel", "temporary", "")
	if err != nil {
		t.Fatal(err)
	}
	within := int64(1)
	req := basicMessageRequest(room, "redact-request", []string{recipient.ID})
	req.ChannelID = channel.ID
	req.ContentText = "uniquesecretexcerpt"
	req.ReplyWithinMS = &within
	sent := mustSend(t, room, req)
	room.clock.Advance(time.Millisecond)
	if err := room.repo.ReconcileReplyDeadlines(room.ctx); err != nil {
		t.Fatal(err)
	}
	page, err := room.repo.ListInbox(room.ctx, room.boot.Human.ID, InboxFilter{})
	if err != nil || len(page.Messages) != 1 {
		t.Fatalf("mail=%+v %v", page, err)
	}
	mail := page.Messages[0]
	prefix, ok := strings.CutSuffix(mail.ContentText, req.ContentText)
	if !ok {
		t.Fatal(mail.ContentText)
	}
	if err := room.repo.DeleteChannel(room.ctx, room.actor, channel.ID, channel.Revision, nil); err != nil {
		t.Fatal(err)
	}
	after, err := room.repo.GetMessageFor(room.ctx, EventViewer{MemberID: room.boot.Human.ID}, mail.ID)
	if err != nil || after.ContentText != prefix+"(deleted)" || after.RegardingMessageID != sent.Message.ID {
		t.Fatalf("mail=%+v %v", after, err)
	}
	waitChannelPurge(t, room)
	var matches int
	if err := room.store.DB().QueryRow(`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH 'uniquesecretexcerpt'`).Scan(&matches); err != nil || matches != 0 {
		t.Fatalf("old excerpt matches=%d %v", matches, err)
	}
	if err := room.store.DB().QueryRow(`SELECT count(*) FROM messages_fts WHERE messages_fts MATCH 'deleted'`).Scan(&matches); err != nil || matches != 1 {
		t.Fatalf("replacement matches=%d %v", matches, err)
	}
}
