package claude

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The Claude MCP schema carries send's mentions to the room unchanged, a
// plain send carries none, and the raw span form is refused.
func TestClaudeMCPForwardsMentions(t *testing.T) {
	room := &fakeRoom{attachment: connectorchat.Attachment{MemberID: "mem_claude", NativeSubject: testSessionID,
		ChannelIDs: []string{"chn_00000000000000000000000040"}}, connected: true}
	connector, err := NewManagedConnector(context.Background(), testSessionID, func(context.Context, string) (Room, error) { return room, nil })
	if err != nil {
		t.Fatal(err)
	}
	client := connectTestMCP(t, connector)
	if attached := callTool(t, client, "attach", map[string]any{"native_subject": testSessionID}); attached.IsError {
		t.Fatalf("attach = %+v", attached)
	}
	send := map[string]any{"idempotency_key": "plain", "channel_id": "chn_00000000000000000000000040",
		"recipient_member_ids": []string{"mem_other"}, "text": "hello @Sam"}
	if result := callTool(t, client, "send", send); result.IsError {
		t.Fatalf("plain send = %+v", result)
	}
	room.mu.Lock()
	plain := room.lastSend
	room.mu.Unlock()
	if plain.Mentions != nil {
		t.Fatalf("plain send carried mentions: %+v", plain)
	}
	send["idempotency_key"] = "mention"
	send["mentions"] = []any{map[string]any{"text": "@Sam", "member_id": "mem_00000000000000000000000004"}}
	if result := callTool(t, client, "send", send); result.IsError {
		t.Fatalf("send with mentions = %+v", result)
	}
	room.mu.Lock()
	got := room.lastSend.Mentions
	room.mu.Unlock()
	if len(got) != 1 || got[0].Text != "@Sam" || got[0].MemberID != "mem_00000000000000000000000004" {
		t.Fatalf("mentions = %+v", got)
	}
	send["idempotency_key"] = "raw"
	send["mentions"] = []any{map[string]any{"start": 6, "length": 4, "kind": "member", "id": "mem_00000000000000000000000004"}}
	if result := callTool(t, client, "send", send); !result.IsError {
		t.Fatal("a raw span was accepted")
	}
	room.mu.Lock()
	before := room.sendCalls
	room.mu.Unlock()
	send["idempotency_key"], send["mentions"] = "null", nil
	if result := callTool(t, client, "send", send); !result.IsError {
		t.Fatal("a null mentions list was accepted")
	}
	room.mu.Lock()
	after := room.sendCalls
	room.mu.Unlock()
	if after != before {
		t.Fatal("a null mentions list reached the room")
	}
}

// The BYOC router's session-scoped send carries mentions to the named
// conversation's room.
func TestClaudeRouterForwardsMentions(t *testing.T) {
	router, fixture := newRouterFixture(t, testSessionID)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = router.NewServer().Run(ctx, serverTransport) }()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "send", Arguments: map[string]any{"session_id": testSessionID,
		"idempotency_key": "k", "channel_id": "chn", "recipient_member_ids": []string{"mem"}, "text": "hi #core",
		"mentions": []any{map[string]any{"text": "#core", "channel_id": "chn_00000000000000000000000008"}}}})
	if err != nil || result.IsError {
		t.Fatalf("send = %+v, %v", result, err)
	}
	_, rooms := fixture.state(testSessionID)
	if len(rooms) != 1 {
		t.Fatal("send did not reach the conversation's room")
	}
	rooms[0].mu.Lock()
	got := rooms[0].lastSend.Mentions
	rooms[0].mu.Unlock()
	if len(got) != 1 || got[0].ChannelID != "chn_00000000000000000000000008" {
		t.Fatalf("mentions = %+v", got)
	}
}
