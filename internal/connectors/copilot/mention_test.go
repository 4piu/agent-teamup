package copilot

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// The Copilot bridge converts send's agent mentions to the core's span on
// the way to POST /v1/messages, refuses the raw span form, and sends a plain
// send as before.
func TestCopilotBridgeForwardsMentions(t *testing.T) {
	transport := &questionTransport{}
	room := newTransportRoom(t, transport, sharedRoomOptions{})
	ctx := context.Background()
	base := `{"idempotency_key":"%s","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_human"],"text":"hi #core"`
	plain := strings.Replace(base, "%s", "plain", 1) + `}`
	mentioning := strings.Replace(base, "%s", "mention", 1) + `,"mentions":[{"text":"#core","channel_id":"chn_00000000000000000000000040"}]}`
	raw := strings.Replace(base, "%s", "raw", 1) + `,"mentions":[{"start":3,"length":5,"kind":"channel","id":"chn_00000000000000000000000040"}]}`
	for _, payload := range []string{plain, mentioning} {
		if _, err := dispatchBridgeOperation(ctx, room, "chat.send", json.RawMessage(payload)); err != nil {
			t.Fatalf("send %s: %v", payload, err)
		}
	}
	if _, err := dispatchBridgeOperation(ctx, room, "chat.send", json.RawMessage(raw)); err == nil {
		t.Fatal("a raw span was accepted")
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.sends) != 2 || strings.Contains(transport.sends[0], "mentions") ||
		!strings.Contains(transport.sends[1], `"mentions":[{"start":3,"length":5,"kind":"channel","id":"chn_00000000000000000000000040"}]`) {
		t.Fatalf("send bodies = %q", transport.sends)
	}
}
