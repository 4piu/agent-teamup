package connectorchat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestChatToolListHasSingleSendWithOptionalReplyTarget(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "tool-list-test", Version: "1"}, nil)
	AddMailboxTools(server, MailboxToolHandlers{
		RoomSnapshot: func(context.Context, *mcp.CallToolRequest, SnapshotRequest) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		},
		History: func(context.Context, *mcp.CallToolRequest, HistoryRequest) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		},
		ReadInstructions: mailboxTestHandler[ReadInstructionsRequest], Message: mailboxTestHandler[MessageRequest],
		Inbox: func(context.Context, *mcp.CallToolRequest, MailboxRequest) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		},
		Send: func(context.Context, *mcp.CallToolRequest, SendRequest) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		},
		Acknowledge: func(context.Context, *mcp.CallToolRequest, AcknowledgeEntriesInput) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		},
		Leave: func(context.Context, *mcp.CallToolRequest, LeaveInput) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		},
	})
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "tool-list-client", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		<-done
		t.Fatal(err)
	}
	defer func() { _ = session.Close(); cancel(); <-done }()
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string]bool{"room_snapshot": true, "read_instructions": true, "message": true, "history": true, "inbox": true, "send": true, "acknowledge": true, "leave": true, "react_add": true, "react_remove": true, "reactions": true,
		"question_batch_submit": true, "question_batch_withdraw": true, "question_batches": true}
	if len(listed.Tools) != len(expected) {
		t.Fatalf("tool count = %d", len(listed.Tools))
	}
	for _, tool := range listed.Tools {
		if !expected[tool.Name] {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		delete(expected, tool.Name)
		if tool.Name != "send" {
			continue
		}
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct {
			Properties map[string]any
			Required   []string
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		if schema.Properties["reply_to_message_id"] == nil || schema.Properties["reply_by"] == nil || schema.Properties["reply_within_ms"] == nil {
			t.Fatalf("reply fields absent: %s", data)
		}
		for _, required := range schema.Required {
			if required == "reply_to_message_id" || required == "reply_by" || required == "reply_within_ms" {
				t.Fatalf("%s must be optional", required)
			}
		}
		within, _ := schema.Properties["reply_within_ms"].(map[string]any)
		by, _ := schema.Properties["reply_by"].(map[string]any)
		hasTypes := func(value map[string]any, wanted ...string) bool {
			types, _ := value["type"].([]any)
			for _, want := range wanted {
				found := false
				for _, got := range types {
					found = found || got == want
				}
				if !found {
					return false
				}
			}
			return true
		}
		if within == nil || within["minimum"] != float64(1) || !hasTypes(within, "integer", "null") || !hasTypes(by, "string", "null") {
			t.Fatalf("reply_within_ms schema = %v", within)
		}
	}
}

func TestUnsupportedToolFailsBeforeAttachment(t *testing.T) {
	for _, method := range []string{"reply", "native_prompt"} {
		t.Run(method, func(t *testing.T) {
			called := false
			err := RunOneCall(context.Background(), strings.NewReader(`{}`), &bytes.Buffer{}, method, func(context.Context) (ToolRoom, error) {
				called = true
				return nil, nil
			})
			if called || !errors.Is(err, ErrUnsupportedToolMethod) || !strings.Contains(err.Error(), "reinstall") {
				t.Fatalf("called=%t err=%v", called, err)
			}
			if _, err := ExecuteTool(context.Background(), nil, method, []byte(`{}`)); !errors.Is(err, ErrUnsupportedToolMethod) {
				t.Fatalf("execute error=%v", err)
			}
		})
	}
}

// Models read presence and activity separately, and a member's observed_at as
// the time of its last observation, never as a duration in the state.
func TestRoomSnapshotDescriptionExplainsObservedAt(t *testing.T) {
	description := MailboxToolDescription("room_snapshot")
	if !strings.Contains(description, "presence says whether it is connected") ||
		!strings.Contains(description, "observed_at when that was observed (not how long it has lasted)") ||
		!strings.Contains(description, "historical marking an earlier session's observation") ||
		!strings.Contains(description, "unknown without observed_at means nothing was reported yet") ||
		!strings.Contains(description, "runtime summarizes an agent's model, context use, limit windows, branch, running subagents, compaction and title") {
		t.Fatalf("room_snapshot description: %s", MailboxToolDescription("room_snapshot"))
	}
}

func TestMailboxDescriptionsComposeReadsActionsAndBatchAcknowledgment(t *testing.T) {
	inbox := MailboxToolDescription("inbox")
	ack := MailboxToolDescription("acknowledge")
	for _, required := range []string{"complete:true", "skip message", "same model response", "Never acknowledge unhandled work", "Reading never acknowledges"} {
		if !strings.Contains(inbox, required) {
			t.Fatalf("inbox description lacks %q: %s", required, inbox)
		}
	}
	for _, required := range []string{"Batch-acknowledge", "same model response", "Never acknowledge unhandled work", "Reading never acknowledges", "closed and not_found"} {
		if !strings.Contains(ack, required) {
			t.Fatalf("acknowledge description lacks %q: %s", required, ack)
		}
	}
}
