package codex

import (
	"context"
	"testing"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mentionSend(key string, mentions any) map[string]any {
	send := map[string]any{"idempotency_key": key, "channel_id": "chn_global", "recipient_member_ids": []string{"mem_other"}, "text": "hello @Sam"}
	if mentions != nil {
		send["mentions"] = mentions
	}
	return send
}

// The Codex connector and BYOC router carry send's mentions to the room; a
// plain send carries none, and the raw span form is refused.
func TestCodexForwardsMentions(t *testing.T) {
	agent := []any{map[string]any{"text": "@Sam", "member_id": "mem_00000000000000000000000004"}}
	raw := []any{map[string]any{"start": 6, "length": 4, "kind": "member", "id": "mem_00000000000000000000000004"}}
	check := func(t *testing.T, room *fakeRoom, call func(string, map[string]any) *mcp.CallToolResult) {
		t.Helper()
		if result := call("send", mentionSend("plain", nil)); result.IsError {
			t.Fatalf("plain send = %+v", result)
		}
		room.mu.Lock()
		plain := room.lastSend
		room.mu.Unlock()
		if plain.Mentions != nil {
			t.Fatalf("plain send carried mentions: %+v", plain)
		}
		if result := call("send", mentionSend("mention", agent)); result.IsError {
			t.Fatalf("send with mentions = %+v", result)
		}
		room.mu.Lock()
		got := room.lastSend.Mentions
		room.mu.Unlock()
		if len(got) != 1 || got[0].Text != "@Sam" || got[0].MemberID != "mem_00000000000000000000000004" {
			t.Fatalf("mentions = %+v", got)
		}
		if result := call("send", mentionSend("raw", raw)); !result.IsError {
			t.Fatal("a raw span was accepted")
		}
		// An explicit null list is refused before the room sees anything.
		room.mu.Lock()
		before := room.sendCalls
		room.mu.Unlock()
		null := mentionSend("null", nil)
		null["mentions"] = nil
		if result := call("send", null); !result.IsError {
			t.Fatal("a null mentions list was accepted")
		}
		room.mu.Lock()
		after := room.sendCalls
		room.mu.Unlock()
		if after != before {
			t.Fatalf("a null mentions list reached the room: %d sends", after-before)
		}
	}
	t.Run("connector", func(t *testing.T) {
		room := &fakeRoom{attachment: Attachment{MemberID: "mem_test", NativeSubject: testThreadID, ChannelIDs: []string{"chn_global"}}}
		client := connectTestMCP(t, newConnector(context.Background(), func(context.Context, string) (Room, error) { return room, nil }))
		call := func(name string, arguments map[string]any) *mcp.CallToolResult {
			t.Helper()
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{"threadId": testThreadID}, Arguments: arguments})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		if attached := call("attach", map[string]any{"native_subject": testThreadID, "source": "startup"}); attached.IsError {
			t.Fatalf("attach = %+v", attached)
		}
		check(t, room, call)
	})
	t.Run("router", func(t *testing.T) {
		room := newRouterTestRoom(testThreadID)
		router := newBYOCRouter(context.Background(), nil, func(context.Context, context.Context, string) (pushRoom, error) {
			return room, nil
		}, func(context.Context, string, string) (localroom.JoinResult, error) {
			return localroom.JoinResult{AuthorityEpoch: 1, Outcome: localroom.JoinEnrolled, MemberID: room.attachment.MemberID, EnrollmentRevision: 1, RoomInstructions: codexTestPolicy(1, "initial room policy")}, nil
		})
		routerTestCleanup(t, router)
		client := connectRouterMCP(t, router)
		call := func(name string, arguments map[string]any) *mcp.CallToolResult {
			t.Helper()
			result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Meta: mcp.Meta{threadIDMetaKey: testThreadID}, Arguments: arguments})
			if err != nil {
				t.Fatal(err)
			}
			return result
		}
		if joined := call("join", map[string]any{"idempotency_key": "join"}); joined.IsError {
			t.Fatalf("join = %+v", joined)
		}
		check(t, &room.fakeRoom, call)
	})
}
