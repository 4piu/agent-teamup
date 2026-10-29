package hold

import (
	"context"
	"encoding/json"
	"errors"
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
			"recipient_member_ids": []any{room.member}, "priority": "urgent", "complete": true, "created_at": "2026-10-11T01:00:00Z",
			"content":    map[string]any{"format": "text/plain", "text": `Check "quotes" & <tags>.`},
			"read_state": []any{map[string]any{"member_id": room.member, "state": "unread"}},
		}}}
		return room
	}
	raw, err := owner.mailboxTool(context.Background(), 7, "inbox", json.RawMessage(`{}`), nil)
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
	seen := append([]string(nil), room.seen...)
	room.mu.Unlock()
	if len(seen) != 1 || seen[0] != messageID {
		t.Fatalf("presented IDs not reported seen: %v", seen)
	}
	if read != 0 {
		t.Fatal("reading the inbox acknowledged an entry")
	}
	if _, err := owner.mailboxTool(context.Background(), 8, "acknowledge", json.RawMessage(`{"ids":["`+messageID+`"]}`), nil); err != nil {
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
		if _, err := owner.mailboxTool(context.Background(), 1, method, json.RawMessage(input), nil); err == nil {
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
	raw, err := owner.toolResult(context.Background(), 1, "status", json.RawMessage(`{}`), nil)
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

// A reader that re-wraps results as MCP tool results gets pages measured in
// that encoding: HTML-escaped text pages smaller than the frame would allow,
// and fits the budget once wrapped.
func TestHoldMeasuresTheReadersResultEnvelope(t *testing.T) {
	saved := holdProjectSettings
	defer func() { holdProjectSettings = saved }()
	policy := settings.Defaults()
	policy.MaxMessageBytes, policy.MaxToolResultBytes, policy.MaxMessageAttachments = 1024, 8192, 1
	policy.LandMessageBytes = 512
	holdProjectSettings = func(context.Context) (settings.Settings, error) { return policy, nil }
	envelope := &resultEnvelope{Kind: "mcp", ProtocolVersion: "2026-07-28", ServerName: "teamup-copilot-managed", ServerVersion: "1"}
	mcpSize, err := resultSizer(1, envelope)
	if err != nil {
		t.Fatal(err)
	}
	read := func(envelope *resultEnvelope) (string, int) {
		owner, fixture := newHoldFixture(t, true, true)
		fixture.next = func() *holdFakeRoom {
			room := newHoldFakeRoom()
			for i := 0; i < 40; i++ {
				id, _ := identity.Generate("msg")
				room.mailbox.Messages = append(room.mailbox.Messages, map[string]any{
					"id": id, "accepted_sequence": i + 1, "sender_member_id": "mem_owner", "channel_id": "chn_00000000000000000000000040",
					"recipient_member_ids": []any{room.member}, "priority": "normal", "complete": true, "created_at": "2026-10-11T01:00:00Z",
					"content":    map[string]any{"format": "text/plain", "text": strings.Repeat("<&>", 100)},
					"read_state": []any{map[string]any{"member_id": room.member, "state": "unread"}},
				})
			}
			return room
		}
		raw, err := owner.mailboxTool(context.Background(), 1, "inbox", json.RawMessage(`{}`), envelope)
		if err != nil {
			t.Fatal(err)
		}
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			t.Fatal(err)
		}
		return text, strings.Count(text, "<&><&><&>")
	}
	framed, framedCount := read(nil)
	wrapped, wrappedCount := read(envelope)
	if size, _ := mcpSize(wrapped); size > 8192 || wrappedCount == 0 {
		t.Fatalf("MCP-wrapped page is %d bytes with %d entries", size, wrappedCount)
	}
	if size, _ := mcpSize(framed); size <= 8192 || framedCount <= wrappedCount {
		t.Fatalf("frame measurement should overfill the MCP result: %d bytes, %d vs %d entries", size, framedCount, wrappedCount)
	}
}

// An unknown envelope and an unreadable budget both fail before the effect.
func TestHoldResultEnvelopeAndPolicyPrecedeEffects(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	sent := 0
	fixture.next = func() *holdFakeRoom {
		room := newHoldFakeRoom()
		room.onSend = func() { sent++ }
		return room
	}
	send := json.RawMessage(`{"idempotency_key":"k","channel_id":"chn_00000000000000000000000040","recipient_member_ids":["mem_0000000000000000000000000d"],"text":"hi"}`)
	if _, err := owner.toolResult(context.Background(), 1, "send", send, &resultEnvelope{Kind: "html"}); err == nil {
		t.Fatal("an unknown envelope was accepted")
	}
	saved := holdProjectSettings
	defer func() { holdProjectSettings = saved }()
	holdProjectSettings = func(context.Context) (settings.Settings, error) {
		return settings.Settings{}, errors.New("config unavailable")
	}
	if _, err := owner.toolResult(context.Background(), 2, "send", send, nil); err == nil {
		t.Fatal("a budget failure was not reported")
	}
	if sent != 0 {
		t.Fatalf("sent %d messages before failing", sent)
	}
	holdProjectSettings = saved
	if _, err := owner.toolResult(context.Background(), 3, "send", send, nil); err != nil || sent != 1 {
		t.Fatalf("a valid send: err %v, sent %d", err, sent)
	}
}

// The acknowledge POST is passive, so the agent's explicit handling
// registers foreground use before it, also on an already attached room.
func TestHoldAcknowledgeRegistersForegroundUse(t *testing.T) {
	owner, fixture := newHoldFixture(t, true, true)
	var uses, others int
	fixture.next = func() *holdFakeRoom {
		room := newHoldFakeRoom()
		room.ensureCtx = func(ctx context.Context) error {
			if connectorchat.IntentOf(ctx) == connectorchat.IntentUse {
				uses++
			} else {
				others++
			}
			return nil
		}
		return room
	}
	if _, err := owner.mailboxTool(context.Background(), 1, "inbox", json.RawMessage(`{}`), nil); err != nil {
		t.Fatal(err)
	}
	before := uses
	if _, err := owner.mailboxTool(context.Background(), 2, "acknowledge", json.RawMessage(`{"ids":["msg_00000000000000000000000040"]}`), nil); err != nil {
		t.Fatal(err)
	}
	if uses != before+1 {
		t.Fatalf("acknowledge on a cached attachment made %d foreground checks, want 1 (passive checks %d)", uses-before, others)
	}
}
