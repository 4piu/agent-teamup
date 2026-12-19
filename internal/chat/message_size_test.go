package chat

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/messagewire"
	"github.com/4piu/agent-teamup/internal/settings"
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
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 1024 })
	if replay, err := send("at-limit", strings.Repeat("a", 16384)); err != nil || !replay.Replayed {
		t.Fatalf("replay after lowering: %#v %v", replay, err)
	}
	if _, err := send("new-after-lowering", strings.Repeat("a", 2000)); !errors.As(err, &tooLarge) {
		t.Fatalf("new message after lowering: %v", err)
	}
	// Within the byte limit but escaping past one result: refused by the result cap.
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 16384 })
	if _, err := send("escapes", strings.Repeat("\x01", 16000)); !errors.As(err, &tooLarge) || tooLarge.Setting != "max_tool_result_bytes" {
		t.Fatalf("escape-heavy message: %v", err)
	}
}

func TestSendOverContentCeilingReportsConfiguredLimit(t *testing.T) {
	room := newRoomFixture(t)
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 2048 })
	request := basicMessageRequest(room, "over-ceiling", []string{room.boot.Human.ID})
	request.ContentText = strings.Repeat("a", settings.MaxMessageBytesCeiling+1)

	_, err := room.repo.SendMessage(room.ctx, room.actor, request)
	want := ErrMessageTooLarge{Setting: "max_message_bytes", Limit: 2048, Size: settings.MaxMessageBytesCeiling + 1}
	var limit *ErrMessageTooLarge
	if !errors.As(err, &limit) || *limit != want || !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("over-ceiling refusal = %v, want %+v", err, want)
	}
}

func TestSendReceiptSizeRefusalRollsBackMail(t *testing.T) {
	for _, text := range []string{strings.Repeat("\"", 16384), strings.Repeat("<&>", 4000), strings.Repeat("\x01", 9500)} {
		t.Run(fmt.Sprintf("byte-%x", text[0]), func(t *testing.T) {
			room := newRoomFixture(t)
			agent := mustAttachAgent(t, room, "size-agent")
			beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
			request := basicMessageRequest(room, "oversized-receipt", []string{agent.Member.ID})
			request.ContentText = text
			_, err := room.repo.SendMessage(room.ctx, room.actor, request)
			var limit *ErrMessageTooLarge
			if !errors.As(err, &limit) || limit.Setting != "max_tool_result_bytes" || limit.Size <= limit.Limit {
				t.Fatalf("size refusal = %v", err)
			}
			for _, table := range []string{"messages", "message_receipts", "message_recipients", "idempotency_records"} {
				if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM "+table); count != 0 {
					t.Fatalf("%s count = %d", table, count)
				}
			}
			if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); count != beforeEvents {
				t.Fatalf("events = %d, want %d", count, beforeEvents)
			}
			request.ContentText = "shortened"
			mustSend(t, room, request) // refused key was not committed
		})
	}
}

func TestSendReceiptCountsEveryRecipientReadState(t *testing.T) {
	policy := settings.Defaults()
	policy.MaxMessageBytes, policy.MaxToolResultBytes, policy.MaxMessageAttachments = 1024, 12000, 1
	room := newRoomFixtureWithConfig(t, Config{Settings: &policy})
	ids := []string{room.boot.Human.ID}
	for i := 1; i < maxMessageRecipients; i++ {
		member, _, err := room.repo.FindOrCreateAgent(room.ctx, AgentSubject{Namespace: "fixture/local", Value: fmt.Sprintf("many-%d", i)}, "Recipient", "")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, member.ID)
	}
	request := basicMessageRequest(room, "many-recipients", ids)
	_, err := room.repo.SendMessage(room.ctx, room.actor, request)
	var limit *ErrMessageTooLarge
	if !errors.As(err, &limit) || limit.Setting != "max_tool_result_bytes" {
		t.Fatalf("recipient receipt refusal = %v", err)
	}
	if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM message_receipts"); count != 0 {
		t.Fatalf("entries = %d", count)
	}
}

func TestSendReceiptBoundaryAndReplayBeforeLoweredLimits(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "receipt-boundary", []string{room.boot.Human.ID})
	request.ContentText = strings.Repeat("<&>", 3000)
	result := mustSend(t, room, request)
	size, err := messagewire.SendReceiptBytes(result.Message.Document(), request.IdempotencyKey)
	if err != nil {
		t.Fatal(err)
	}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = size })
	request.IdempotencyKey = "receipt-boundar2" // same length, exact size
	result = mustSend(t, room, request)
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = size - 1 })
	request.IdempotencyKey = "receipt-boundar3"
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("one-byte overflow admitted")
	}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxMessageBytes = 1024 })
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = 8192 })
	request.IdempotencyKey = "receipt-boundar2"
	replayed, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil || !replayed.Replayed || replayed.Message.ID != result.Message.ID {
		t.Fatalf("lowered replay=%+v err=%v", replayed, err)
	}
}

func TestBridgeSendReceiptIncludesSelectorAndSourceBeforeCommit(t *testing.T) {
	room := newRoomFixture(t)
	bridge := installBridgeServiceFixture(t, room)
	request := basicMessageRequest(room, "bridge-encoded-limit", []string{room.boot.Human.ID})
	request.SelectorProvenance = []byte(`{"selection":"` + strings.Repeat("<&>", 4500) + `"}`)
	beforeEvents := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events")
	_, err := room.repo.SendBridgeMessage(room.ctx, bridge, BridgeSource{ExternalSystem: "example", ExternalActorRef: "external-user"}, request)
	var limit *ErrMessageTooLarge
	if !errors.As(err, &limit) || limit.Setting != "max_tool_result_bytes" {
		t.Fatalf("bridge encoded refusal = %v", err)
	}
	for _, table := range []string{"messages", "message_receipts", "message_bridge_sources", "bridge_message_idempotency"} {
		if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM "+table); count != 0 {
			t.Fatalf("%s count=%d", table, count)
		}
	}
	if count := queryCount(t, room.store.DB(), "SELECT count(*) FROM durable_events"); count != beforeEvents {
		t.Fatalf("bridge refusal committed event")
	}
	request.SelectorProvenance = []byte(`{"selection":"explicit"}`)
	result, err := room.repo.SendBridgeMessage(room.ctx, bridge, BridgeSource{ExternalSystem: "example", ExternalActorRef: strings.Repeat("<", 256)}, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Message.Document().Source.ExternalActorRef != strings.Repeat("<", 256) {
		t.Fatal("source lost from size projection")
	}
}

func TestEncodedSizeRefusalAdmitsNothing(t *testing.T) {
	room := newRoomFixture(t)
	request := basicMessageRequest(room, "size-before-rate", []string{room.boot.Human.ID})
	request.ContentText = strings.Repeat("<&>", 4000)
	if _, err := room.repo.SendMessage(room.ctx, room.actor, request); err == nil {
		t.Fatal("oversized receipt admitted")
	}
	request.ContentText = "short"
	mustSend(t, room, request)
}

// Admission measures the new message with the empty reactions object only.
// Reactions on other messages, or later on this one, never change what a new
// send may contain, and a replay is spared like any later read.
func TestSendAdmissionCountsOnlyAnEmptyReactionsObject(t *testing.T) {
	room := newRoomFixture(t)
	target := reactionMessage(t, room, "reacted-target")
	for index, value := range emoticons(t, 20) {
		react(t, room, room.actor, ReactionAdd, target, value, fmt.Sprintf("admission-%d", index))
	}
	request := basicMessageRequest(room, "reply-boundary", []string{room.boot.Human.ID})
	request.ReplyToMessageID = target
	first := mustSend(t, room, request)
	if document := first.Message.Document(); document.Reactions.Sequence != 0 || len(document.Reactions.Items) != 0 || document.Reactions.NextCursor != nil {
		t.Fatalf("new message reactions = %+v", document.Reactions)
	}
	size, err := messagewire.SendReceiptBytes(first.Message.Document(), request.IdempotencyKey)
	if err != nil {
		t.Fatal(err)
	}
	room.repo.settings.UpdateForTest(func(s *settings.Settings) { s.MaxToolResultBytes = size })
	request.IdempotencyKey = "reply-boundar2" // same length, exact size
	second := mustSend(t, room, request)
	for index, value := range emoticons(t, 10) {
		react(t, room, room.actor, ReactionAdd, second.Message.ID, value, fmt.Sprintf("after-%d", index))
	}
	replayed, err := room.repo.SendMessage(room.ctx, room.actor, request)
	if err != nil || !replayed.Replayed || len(replayed.Message.Reactions.Items) != 10 {
		t.Fatalf("replay after reactions = %+v, %v", replayed.Message.Reactions, err)
	}
}
