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
			"id": messageID, "accepted_sequence": 4, "sender_member_id": "mem_owner", "channel_id": "chn_global",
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

// An unprojected read is refused above the budget instead of being returned.
func TestHoldUnprojectedReadAboveTheBudgetFails(t *testing.T) {
	previous := holdProjectSettings
	t.Cleanup(func() { holdProjectSettings = previous })
	holdProjectSettings = func(context.Context) (settings.Settings, error) {
		selected := settings.Defaults()
		selected.MaxToolResultBytes = 32
		return selected, nil
	}
	if err := boundUnprojected(context.Background(), 1, "room_snapshot", map[string]any{"members": strings.Repeat("x", 64)}); err == nil {
		t.Fatal("an oversized snapshot was served")
	}
	if err := boundUnprojected(context.Background(), 1, "send", map[string]any{"message": strings.Repeat("x", 64)}); err != nil {
		t.Fatalf("a mutation receipt was bounded: %v", err)
	}
}

// History is rendered by the shared history renderer and returned as text.
func TestHoldHistoryIsRenderedText(t *testing.T) {
	owner, _ := newHoldFixture(t, true, true)
	raw, err := owner.mailboxTool(context.Background(), 3, "history", json.RawMessage(`{"channel_id":"chn_global"}`))
	if err != nil {
		t.Fatal(err)
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil || !strings.Contains(text, "No messages in this history page.") {
		t.Fatalf("history result = %s", raw)
	}
	if _, err := owner.mailboxTool(context.Background(), 4, "history", json.RawMessage(`{"after_sequence":1,"at_or_before_sequence":2}`)); err == nil {
		t.Fatal("conflicting history cursors were accepted")
	}
}
