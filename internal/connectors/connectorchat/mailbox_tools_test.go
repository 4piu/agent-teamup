package connectorchat

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mailboxTestHandler[I any](context.Context, *mcp.CallToolRequest, I) (*mcp.CallToolResult, any, error) {
	return MailboxMCPText("one text result")
}

func TestMailboxToolsExposePerEntryAckAndForwardInboxOnly(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "mailbox-tools", Version: "1"}, nil)
	var acknowledgments [][]string
	var inboxes []MailboxRequest
	AddMailboxTools(server, MailboxToolHandlers{
		RoomSnapshot: mailboxTestHandler[SnapshotRequest], ReadInstructions: mailboxTestHandler[ReadInstructionsRequest],
		History: mailboxTestHandler[HistoryRequest], Message: mailboxTestHandler[MessageRequest],
		Send: mailboxTestHandler[SendRequest], Leave: mailboxTestHandler[LeaveInput],
		Inbox: func(_ context.Context, _ *mcp.CallToolRequest, request MailboxRequest) (*mcp.CallToolResult, any, error) {
			inboxes = append(inboxes, request)
			return MailboxMCPText("unread page")
		},
		Acknowledge: func(_ context.Context, _ *mcp.CallToolRequest, request AcknowledgeEntriesInput) (*mcp.CallToolResult, any, error) {
			if _, err := EncodeMailboxAcknowledgment(request.IDs); err != nil {
				return nil, nil, err
			}
			acknowledgments = append(acknowledgments, request.IDs)
			return MailboxMCPText("acknowledged IDs")
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "mailbox-test", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		cancel()
		<-done
		t.Fatal(err)
	}
	defer func() { _ = session.Close(); cancel(); <-done }()
	list, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"room_snapshot": true, "read_instructions": true, "history": true, "inbox": true, "message": true, "send": true, "acknowledge": true, "leave": true, "react_add": true, "react_remove": true, "reactions": true,
		"question_batch_submit": true, "question_batch_withdraw": true, "question_batches": true}
	for _, tool := range list.Tools {
		if !want[tool.Name] {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		delete(want, tool.Name)
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema struct{ Properties map[string]json.RawMessage }
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
		switch tool.Name {
		case "history":
			if schema.Properties["query"] == nil || !strings.Contains(tool.Description, "8192 UTF-8 bytes") {
				t.Fatalf("search schema/description = %s / %s", data, tool.Description)
			}
		case "inbox":
			if schema.Properties["at_or_before_sequence"] != nil || schema.Properties["channel_id"] == nil || schema.Properties["after_sequence"] == nil {
				t.Fatalf("inbox schema = %s", data)
			}
		case "acknowledge":
			if schema.Properties["through_sequence"] != nil || schema.Properties["ids"] == nil {
				t.Fatalf("ack schema = %s", data)
			}
		}
		if strings.Contains(tool.Description, "inbox cursor") {
			t.Fatalf("obsolete tool description: %s", tool.Description)
		}
	}
	if len(want) != 0 {
		t.Fatal("missing tools", want)
	}
	for _, request := range []*mcp.CallToolParams{
		{Name: "acknowledge", Arguments: map[string]any{"through_sequence": 20}},
		{Name: "inbox", Arguments: map[string]any{"at_or_before_sequence": 20}},
	} {
		result, err := session.CallTool(ctx, request)
		if err == nil && !result.IsError {
			t.Fatalf("predecessor request accepted: %+v", request)
		}
	}
	if len(acknowledgments) != 0 || len(inboxes) != 0 {
		t.Fatal("invalid arguments reached a handler")
	}
	ids := []string{"msg_00000000000000000000000000", "ntc_00000000000000000000000000"}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "acknowledge", Arguments: map[string]any{"ids": ids}})
	if err != nil || result.IsError || !reflect.DeepEqual(acknowledgments, [][]string{ids}) {
		t.Fatalf("ack = %+v, %v, %v", result, acknowledgments, err)
	}
	if result.StructuredContent != nil || len(result.Content) != 1 {
		t.Fatalf("message content duplicated: %+v", result)
	}
	if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "inbox", Arguments: map[string]any{}}); err != nil || len(inboxes) != 1 || inboxes[0].AfterSequence != 0 {
		t.Fatalf("oldest unread default: %+v, %v", inboxes, err)
	}
}
