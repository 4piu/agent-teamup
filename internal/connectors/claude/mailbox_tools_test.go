package claude

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Unit tests run outside a Teamup project; they use the default settings.
func init() {
	defaultProjectSettings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
}

func mailboxTestConnector(t *testing.T, room *fakeRoom) (*Connector, *atomic.Int32) {
	t.Helper()
	var builds atomic.Int32
	connector, err := NewBYOCConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) {
		builds.Add(1)
		return room, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	connector.settings = func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }
	return connector, &builds
}

func toolText(t *testing.T, result *mcp.CallToolResult) string {
	t.Helper()
	if result.IsError && len(result.Content) == 1 {
		if text, ok := result.Content[0].(*mcp.TextContent); ok {
			t.Fatalf("mailbox tool failed: %s", text.Text)
		}
	}
	if result.IsError || len(result.Content) != 1 || result.StructuredContent != nil {
		t.Fatalf("mailbox result is not one text block: %+v", result)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("mailbox result content = %T", result.Content[0])
	}
	return text.Text
}

// Inbox is rendered text only, never duplicated as structured content, and
// reading it acknowledges nothing; acknowledge forwards exactly the IDs.
func TestClaudeMailboxToolsRenderTextAndAcknowledgeExactIDs(t *testing.T) {
	messageID, err := identity.Generate("msg")
	if err != nil {
		t.Fatal(err)
	}
	room := byocRoom()
	room.mailbox = connectorchat.MailboxPage{Messages: []map[string]any{{
		"id": messageID, "accepted_sequence": 7, "sender_member_id": "mem_owner",
		"channel_id": "chn_global", "recipient_member_ids": []any{"mem_claude"}, "priority": "normal",
		"created_at": "2026-10-11T01:00:00Z", "content": map[string]any{"format": "text/plain", "text": "Ship it."},
		"read_state": []any{map[string]any{"member_id": "mem_claude", "state": "unread"}},
	}}}
	connector, _ := mailboxTestConnector(t, room)
	client := connectTestMCP(t, connector)
	inbox := toolText(t, callTool(t, client, "inbox", map[string]any{}))
	if !strings.Contains(inbox, "["+messageID+"]") || !strings.Contains(inbox, "Ship it.") {
		t.Fatalf("inbox text = %q", inbox)
	}
	room.mu.Lock()
	acknowledged := len(room.acknowledged)
	room.mu.Unlock()
	if acknowledged != 0 {
		t.Fatal("reading the inbox acknowledged an entry")
	}
	receipt := toolText(t, callTool(t, client, "acknowledge", map[string]any{"ids": []string{messageID}}))
	room.mu.Lock()
	got := append([]string(nil), room.acknowledged...)
	room.mu.Unlock()
	if len(got) != 1 || got[0] != messageID || !strings.Contains(receipt, "not_found") {
		t.Fatalf("acknowledged %v, receipt %q", got, receipt)
	}
}

// Invalid mailbox input is refused before the room is acquired; the paged
// snapshot and instruction forms fail explicitly until they are projected.
func TestClaudeMailboxToolsRefuseBeforeAcquisition(t *testing.T) {
	connector, builds := mailboxTestConnector(t, byocRoom())
	client := connectTestMCP(t, connector)
	for name, arguments := range map[string]map[string]any{
		"acknowledge": {"ids": []string{}},
		"message":     {"id": "not-an-id"},
		"inbox":       {"limit": 101},
	} {
		if result := callTool(t, client, name, arguments); !result.IsError {
			t.Fatalf("%s accepted invalid input: %+v", name, result)
		}
	}
	if builds.Load() != 0 {
		t.Fatalf("invalid input acquired the room %d times", builds.Load())
	}
	cursor := map[string]any{"cursor": map[string]any{"kind": "member", "after_id": "mem_claude", "through_sequence": 1}}
	if result := callTool(t, client, "room_snapshot", cursor); !result.IsError {
		t.Fatal("a snapshot continuation was served before its projection exists")
	}
	if result := callTool(t, client, "read_instructions", map[string]any{"channel_id": "chn_global"}); !result.IsError {
		t.Fatal("a per-channel instruction read was served before its projection exists")
	}
}

// An unprojected structured read is served only when its whole encoded result
// fits the budget; a larger one fails explicitly instead of being returned.
func TestClaudeUnprojectedReadsFailExplicitlyAboveTheBudget(t *testing.T) {
	connector, _ := mailboxTestConnector(t, byocRoom())
	client := connectTestMCP(t, connector)
	if result := callTool(t, client, "room_snapshot", map[string]any{}); result.IsError {
		t.Fatalf("a small snapshot was refused: %+v", result)
	}
	connector.settings = func(context.Context) (settings.Settings, error) {
		selected := settings.Defaults()
		selected.MaxToolResultBytes = 64
		return selected, nil
	}
	for _, name := range []string{"room_snapshot", "read_instructions"} {
		if result := callTool(t, client, name, map[string]any{}); !result.IsError {
			t.Fatalf("%s returned a result above the budget: %+v", name, result)
		}
	}
}
