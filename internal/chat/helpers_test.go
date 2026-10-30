package chat

import (
	"testing"
	"time"
)

func simplifiedStatus(t *testing.T, room *roomFixture, agent AgentAttachment, status string, support NativeSupport) {
	t.Helper()
	room.clock.Advance(time.Nanosecond)
	observed := room.clock.Now()
	request := AgentStatusRequest{Status: status, ObservedAt: &observed, NativeSupport: support}
	if status == "unavailable" {
		request.Reason = reason("quota", "Native quota is temporarily unavailable.")
	}
	if _, err := room.repo.PublishAgentStatus(room.ctx, agent.Issued.Handle, request); err != nil {
		t.Fatal(err)
	}
}

func simplifiedSend(t *testing.T, room *roomFixture, memberID, key, priority, channelID string) SendMessageResult {
	t.Helper()
	if channelID == "" {
		channelID = room.boot.Global.ID
	}
	result, err := room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: key, ChannelID: channelID, RecipientIDs: []string{memberID}, Priority: priority, ContentFormat: "text/plain", ContentText: key})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func entryState(t *testing.T, room *roomFixture, messageID, memberID string) string {
	t.Helper()
	var state string
	if err := room.store.DB().QueryRow(`SELECT CASE WHEN seen_at_us IS NULL THEN 'unseen' ELSE 'seen' END FROM message_receipts WHERE message_id = ? AND member_id = ?`,
		messageID, memberID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}
