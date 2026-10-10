package codex

import (
	"context"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/roomtest"
)

func TestSendRejectsNullSuccessWithoutPanic(t *testing.T) {
	wire := roomtest.NewWire()
	wire.Set("room", "POST", "/v1/messages", roomtest.Reply{Status: 201, Body: "null\n"})
	room := testSharedCodexRoom(t, wire, nil)
	_, err := room.send(context.Background(), sendRequest{
		IdempotencyKey: "stable-operation", ChannelID: "chn_global",
		RecipientMemberIDs: []string{"mem_other"}, Text: "hello",
	})
	if err == nil || !strings.Contains(err.Error(), "empty message response") {
		t.Fatalf("null success error = %v", err)
	}
	for _, request := range wire.Requests() {
		if request.Path == "/v1/messages" && request.IdempotencyKey != "stable-operation" {
			t.Fatalf("idempotency key = %q", request.IdempotencyKey)
		}
	}
}
func TestSendDoesNotRetryApplicationFailure(t *testing.T) {
	wire := roomtest.NewWire()
	wire.Set("room", "POST", "/v1/messages", roomtest.Reply{Status: 400, Body: `{"error":{"code":"invalid_request"}}`})
	room := testSharedCodexRoom(t, wire, nil)
	_, err := room.send(context.Background(), sendRequest{
		IdempotencyKey: "stable-operation", ChannelID: "chn_global",
		RecipientMemberIDs: []string{"mem_other"}, Text: "hello",
	})
	calls := wire.Count("room", "POST", "/v1/messages")
	if localroom.APIErrorCode(err) != "invalid_request" || calls != 1 {
		t.Fatalf("application failure = %v, calls = %d", err, calls)
	}
}
