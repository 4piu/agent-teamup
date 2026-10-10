package chat

import (
	"errors"
	"strings"
	"testing"
)

func TestSendSizeLimitsNameTheSettingAndSpareReplays(t *testing.T) {
	room := newRoomFixture(t)
	agent := mustAttachAgent(t, room, "size-reader")
	send := func(key, text string) (SendMessageResult, error) {
		return room.repo.SendMessage(room.ctx, room.actor, SendMessageRequest{IdempotencyKey: key,
			ChannelID: room.boot.Global.ID, RecipientIDs: []string{agent.Member.ID}, Priority: "normal",
			ContentFormat: "text/plain", ContentText: text})
	}
	// Default 16 KiB: exactly the limit is accepted, one byte over is refused.
	if _, err := send("at-limit", strings.Repeat("a", 16384)); err != nil {
		t.Fatalf("message at the limit: %v", err)
	}
	_, err := send("over-limit", strings.Repeat("a", 16385))
	var tooLarge *ErrMessageTooLarge
	if !errors.As(err, &tooLarge) || tooLarge.Setting != "max_message_bytes" || !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("over the limit: %v", err)
	}
	// Lowering the limit never breaks the exact replay of an accepted message.
	room.repo.settings.MaxMessageBytes = 1024
	if replay, err := send("at-limit", strings.Repeat("a", 16384)); err != nil || !replay.Replayed {
		t.Fatalf("replay after lowering: %#v %v", replay, err)
	}
	if _, err := send("new-after-lowering", strings.Repeat("a", 2000)); !errors.As(err, &tooLarge) {
		t.Fatalf("new message after lowering: %v", err)
	}
	// Within the byte limit but escaping past one result: refused by the result cap.
	room.repo.settings.MaxMessageBytes = 16384
	if _, err := send("escapes", strings.Repeat("\x01", 16000)); !errors.As(err, &tooLarge) || tooLarge.Setting != "max_tool_result_bytes" {
		t.Fatalf("escape-heavy message: %v", err)
	}
}
