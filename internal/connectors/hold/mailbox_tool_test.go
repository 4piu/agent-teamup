package hold

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
)

// Unit tests run outside a Teamup project; they use the default settings.
func init() {
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
}

// A mailbox entry tool returns its rendered text as one JSON string, which
// plugins present verbatim; reading acknowledges nothing, and acknowledge
// forwards exactly the submitted IDs.
func TestHoldMailboxToolsReturnTextAndAcknowledgeExactIDs(t *testing.T) {
	messageID, err := identity.Generate("msg")
	if err != nil {
		t.Fatal(err)
	}
	owner, fixture := newHoldFixture(t, true, true)
	fixture.next = func() *holdFakeRoom {
		room := newHoldFakeRoom()
		room.mailbox = connectorchat.MailboxPage{Messages: []map[string]any{{
			"id": messageID, "accepted_sequence": 4, "sender_member_id": "mem_owner", "channel_id": "chn_00000000000000000000000040",
			"recipient_member_ids": []any{room.member}, "priority": "priority", "created_at": "2026-10-11T01:00:00Z",
			"content":    map[string]any{"format": "text/plain", "text": `Check "quotes" & <tags>.`},
			"read_state": []any{map[string]any{"member_id": room.member, "state": "unread"}},
		}}}
		return room
	}
	raw, err := owner.mailboxTool(context.Background(), 7, "inbox", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("inbox result is not a JSON string: %s", raw)
	}
	if !strings.Contains(text, "["+messageID+"]") || !strings.Contains(text, `Check "quotes" & <tags>.`) {
		t.Fatalf("inbox text = %q", text)
	}
	room := fixture.room(0)
	room.mu.Lock()
	read := len(room.acknowledged)
	room.mu.Unlock()
	if read != 0 {
		t.Fatal("reading the inbox acknowledged an entry")
	}
	if _, err := owner.mailboxTool(context.Background(), 8, "acknowledge", json.RawMessage(`{"ids":["`+messageID+`"]}`)); err != nil {
		t.Fatal(err)
	}
	room.mu.Lock()
	acknowledged := append([]string(nil), room.acknowledged...)
	room.mu.Unlock()
	if len(acknowledged) != 1 || acknowledged[0] != messageID {
		t.Fatalf("acknowledged %v", acknowledged)
	}
}

// Invalid mailbox input is refused before the hold attaches.
func TestHoldMailboxToolsRefuseInvalidInputBeforeAttaching(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	for method, input := range map[string]string{"acknowledge": `{"ids":[]}`, "message": `{"id":"x"}`, "inbox": `{"limit":101}`} {
		if _, err := owner.mailboxTool(context.Background(), 1, method, json.RawMessage(input)); err == nil {
			t.Fatalf("%s accepted %s", method, input)
		}
	}
	if fixture.buildCount() != 0 {
		t.Fatalf("invalid input attached %d rooms", fixture.buildCount())
	}
}

// The budget measures the exact frame line, escaping included.
func TestHoldToolResponseSizeIsTheEncodedFrame(t *testing.T) {
	text := "a \"quoted\" <tag> & line\n"
	size, err := toolResponseSize(12, text)
	if err != nil {
		t.Fatal(err)
	}
	result, _ := encodeHoldJSON(text)
	frame, _ := encodeHoldJSON(managedFrame{Kind: "tool_response", ID: 12, Result: result})
	if size != len(frame)+1 || !strings.Contains(string(frame), "<tag>") {
		t.Fatalf("size %d, frame %d bytes: %s", size, len(frame), frame)
	}
}

// A partial instruction read consumes only the channels it presented at the
// same or a newer revision; another channel's pending removal stays pending.
func TestHoldPartialInstructionReadConsumesOnlyWhatItShowed(t *testing.T) {
	p := &holdPresentation{pending: map[string]connectorchat.Instruction{
		"chn_a": {ChannelID: "chn_a", Revision: 2, Text: "new"},
		"chn_b": {ChannelID: "chn_b", Revision: 3, Removed: true},
		"chn_c": {ChannelID: "chn_c", Revision: 5, Text: "newest"},
	}}
	p.consumePresented([]connectorchat.Instruction{
		{ChannelID: "chn_a", Revision: 2, Text: "new"},
		{ChannelID: "chn_c", Revision: 4, Text: "older"},
	})
	if _, ok := p.pending["chn_a"]; ok {
		t.Fatal("the presented update stayed pending")
	}
	if _, ok := p.pending["chn_b"]; !ok {
		t.Fatal("an unshown removal was consumed")
	}
	if _, ok := p.pending["chn_c"]; !ok {
		t.Fatal("an older read consumed a newer pending update")
	}
}

// drainingRoom records a draining initial-instruction read.
type drainingRoom struct {
	*holdFakeRoom
	drained bool
}

func (r *drainingRoom) AcknowledgeInitialInstructions() connectorchat.Attachment {
	r.drained = true
	return r.Attachment()
}

// Nothing the managed hold forwards drains instructions before presenting.
func TestManagedForwardingNeverDrainsInstructions(t *testing.T) {
	room := &drainingRoom{holdFakeRoom: newHoldFakeRoom()}
	for _, method := range []string{"status", "send"} {
		input := `{}`
		if method == "send" {
			input = `{"idempotency_key":"k","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_peer"],"text":"hi"}`
		}
		if _, err := connectorchat.ExecuteTool(context.Background(), pendingKeptRoom{room}, method, []byte(input)); err != nil {
			t.Fatal(err)
		}
	}
	if room.drained {
		t.Fatal("a forwarded call drained the initial instructions")
	}
}

// Status never copies instruction bodies: a large legal instruction cannot
// make it exceed the result budget.
func TestHoldStatusCarriesNoInstructionBodies(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	fixture.next = func() *holdFakeRoom {
		room := newHoldFakeRoom()
		room.instructions[0].Text = strings.Repeat("\"\x00", 10000)
		return room
	}
	raw, err := owner.toolResult(context.Background(), 1, "status", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatal(err)
	}
	size, err := toolResponseSize(1, text)
	if err != nil {
		t.Fatal(err)
	}
	if size > int(settings.Defaults().MaxToolResultBytes) || strings.Contains(text, `"instructions"`) || strings.Contains(text, `"channel_ids"`) {
		t.Fatalf("status embedded instruction bodies: %d bytes", size)
	}
}
