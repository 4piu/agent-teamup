package opencode

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/settings"
)

// The OpenCode bridge carries send's mentions in the agent form, refuses
// the raw span form, and leaves a plain send as it was.
func TestOpenCodeBridgeForwardsMentions(t *testing.T) {
	room := newPersistentFakeRoom(connectorchat.Attachment{MemberID: "mem_00000000000000000000000004", NativeSubject: testSessionID})
	run := func(payload string) error {
		raw := json.RawMessage(payload)
		if err := validateModelTool("send", raw); err != nil {
			return err
		}
		_, _, err := executeModelToolWithPolicy(context.Background(), room, "send", raw, nil, settings.Defaults())
		return err
	}
	base := `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000004","recipient_member_ids":["mem_00000000000000000000000005"],"text":"hi @Sam"`
	if err := run(base + `}`); err != nil || room.sent.Mentions != nil {
		t.Fatalf("plain send = %+v, %v", room.sent, err)
	}
	if err := run(base + `,"mentions":[{"text":"@Sam","occurrence":1,"member_id":"mem_00000000000000000000000005"}]}`); err != nil ||
		len(room.sent.Mentions) != 1 || room.sent.Mentions[0].MemberID != "mem_00000000000000000000000005" {
		t.Fatalf("send with mentions = %+v, %v", room.sent, err)
	}
	if err := run(base + `,"mentions":[{"start":3,"length":4,"kind":"member","id":"mem_00000000000000000000000005"}]}`); err == nil {
		t.Fatal("a raw span was accepted")
	}
}
