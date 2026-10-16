package claude

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		"channel_id": "chn_00000000000000000000000040", "recipient_member_ids": []any{"mem_claude"}, "priority": "normal", "complete": true,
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
	seen := append([]string(nil), room.seen...)
	room.mu.Unlock()
	if len(seen) != 1 || seen[0] != messageID {
		t.Fatalf("presented IDs not reported seen: %v", seen)
	}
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

// Invalid input to any rendered tool is refused before the room is acquired.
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
	for name, arguments := range map[string]map[string]any{
		"room_snapshot":     {"cursor": map[string]any{"kind": "edge", "after_id": "x", "through_sequence": 1}},
		"read_instructions": {"channel_id": "chn_00000000000000000000000040", "after_channel_id": "chn_00000000000000000000000040"},
		"history":           {"after_sequence": 1, "at_or_before_sequence": 2},
	} {
		if result := callTool(t, client, name, arguments); !result.IsError {
			t.Fatalf("%s accepted invalid input: %+v", name, result)
		}
	}
	if builds.Load() != 0 {
		t.Fatalf("invalid projection input acquired the room %d times", builds.Load())
	}
}

// Snapshot and instruction reads are rendered text from the shared
// projections, measured as the MCP result that carries them.
func TestClaudeSnapshotAndInstructionsAreRenderedText(t *testing.T) {
	room := byocRoom()
	room.attachment.MemberID = fakeSnapshotMemberID
	connector, _ := mailboxTestConnector(t, room)
	client := connectTestMCP(t, connector)
	snapshot := toolText(t, callTool(t, client, "room_snapshot", map[string]any{}))
	if !strings.Contains(snapshot, `"id":"`+fakeSnapshotMemberID+`"`) || !strings.Contains(snapshot, `"has_more":false`) {
		t.Fatalf("snapshot text = %q", snapshot)
	}
	instructions := toolText(t, callTool(t, client, "read_instructions", map[string]any{}))
	if !strings.Contains(instructions, `"instructions":[]`) {
		t.Fatalf("instructions text = %q", instructions)
	}
}

// A rendered result carries a pending instruction change that fits, and only
// that change stops being pending.
func TestClaudeRenderedResultPresentsFittingInstructionUpdates(t *testing.T) {
	channelID, err := identity.Generate("chn")
	if err != nil {
		t.Fatal(err)
	}
	room := byocRoom()
	room.attachment.MemberID = fakeSnapshotMemberID
	room.updates = []connectorchat.Instruction{{ChannelID: channelID, Revision: 2, Text: "Keep replies short."}}
	connector, _ := mailboxTestConnector(t, room)
	client := connectTestMCP(t, connector)
	text := toolText(t, callTool(t, client, "inbox", map[string]any{}))
	if !strings.Contains(text, "# Channel instruction updates") || !strings.Contains(text, "Keep replies short.") {
		t.Fatalf("inbox text lacks the pending update: %q", text)
	}
	if pending := room.PendingInstructionUpdates(); len(pending) != 0 {
		t.Fatalf("presented update stayed pending: %+v", pending)
	}
	if again := toolText(t, callTool(t, client, "inbox", map[string]any{})); strings.Contains(again, "Keep replies short.") {
		t.Fatal("a presented update was repeated")
	}
}

// textResult splits a receipt text result into its JSON body and the
// instruction updates section, if any.
func textResult(t *testing.T, result *mcp.CallToolResult) (map[string]any, []map[string]any) {
	t.Helper()
	if result.IsError || len(result.Content) != 1 || result.StructuredContent != nil {
		t.Fatalf("result is not one text block: %+v", result)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	bodyText, updatesText, _ := strings.Cut(text, "\n\n# Channel instruction updates\n")
	var body map[string]any
	if err := json.Unmarshal([]byte(bodyText), &body); err != nil {
		t.Fatalf("receipt body %q: %v", bodyText, err)
	}
	var updates []map[string]any
	if updatesText != "" {
		updatesText, _, _ = strings.Cut(updatesText, "\n\n")
		if err := json.Unmarshal([]byte(updatesText), &updates); err != nil {
			t.Fatalf("instruction updates %q: %v", updatesText, err)
		}
	}
	return body, updates
}

// consumeBarrierRoom holds the first consumption until released.
type consumeBarrierRoom struct {
	*fakeRoom
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (r *consumeBarrierRoom) ConsumePresentedInstructions(shown []connectorchat.Instruction) int {
	if r.calls.Add(1) == 1 {
		close(r.entered)
		<-r.release
	}
	return r.fakeRoom.ConsumePresentedInstructions(shown)
}

// Concurrent results, receipts or rendered reads, present a pending change
// once: a second result waits until the first has consumed what it showed.
func TestClaudeConcurrentResultsPresentAnInstructionOnce(t *testing.T) {
	channelID, err := identity.Generate("chn")
	if err != nil {
		t.Fatal(err)
	}
	for _, second := range []string{"receipt", "rendered"} {
		t.Run(second, func(t *testing.T) {
			room := &consumeBarrierRoom{fakeRoom: byocRoom(), entered: make(chan struct{}), release: make(chan struct{})}
			room.attachment.MemberID = fakeSnapshotMemberID
			room.updates = []connectorchat.Instruction{{ChannelID: channelID, Revision: 2, Text: "unique instruction"}}
			connector := &Connector{settings: func(context.Context) (settings.Settings, error) { return settings.Defaults(), nil }}
			type outcome struct {
				text string
				err  error
			}
			results := make(chan outcome, 2)
			collect := func(result *mcp.CallToolResult, err error) {
				text := ""
				if err == nil {
					text = result.Content[0].(*mcp.TextContent).Text
				}
				results <- outcome{text, err}
			}
			go func() {
				result, _, err := connector.receiptResult(context.Background(), nil, room, map[string]any{"attached": true})
				collect(result, err)
			}()
			<-room.entered
			go func() {
				if second == "receipt" {
					result, _, err := connector.receiptResult(context.Background(), nil, room, map[string]any{"attached": true})
					collect(result, err)
					return
				}
				presentation := connectorchat.MailboxPresentation{MaxBytes: 65536, EncodedSize: connectorchat.MailboxMCPTextSizer(nil, claudeImplementation)}
				rendered, err := connector.present(room, connectorchat.RenderedMailbox{Text: "page"}, presentation)
				results <- outcome{rendered.Text, err}
			}()
			select {
			case early := <-results:
				t.Fatalf("a second result finished while the first was presenting: %+v", early)
			case <-time.After(200 * time.Millisecond):
			}
			close(room.release)
			presented := 0
			for range 2 {
				result := <-results
				if result.err != nil {
					t.Fatal(result.err)
				}
				if strings.Contains(result.text, "unique instruction") {
					presented++
				}
			}
			if presented != 1 {
				t.Fatalf("the pending change was presented %d times", presented)
			}
		})
	}
}
