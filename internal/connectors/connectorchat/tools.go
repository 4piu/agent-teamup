package connectorchat

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type EmptyInput struct{}

type InboxRequest struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty" jsonschema:"read addressed messages after this durable sequence"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty" jsonschema:"read the newest addressed page at or before this durable sequence"`
	Limit              int    `json:"limit,omitempty" jsonschema:"page size from 1 through 100"`
}

type AcknowledgeInput struct {
	ThroughSequence int64 `json:"through_sequence" jsonschema:"highest addressed message sequence fully processed"`
}

type ToolHandlers struct {
	RoomSnapshot func(context.Context, *mcp.CallToolRequest, EmptyInput) (*mcp.CallToolResult, any, error)
	History      func(context.Context, *mcp.CallToolRequest, HistoryRequest) (*mcp.CallToolResult, any, error)
	Inbox        func(context.Context, *mcp.CallToolRequest, InboxRequest) (*mcp.CallToolResult, any, error)
	Send         func(context.Context, *mcp.CallToolRequest, SendRequest) (*mcp.CallToolResult, any, error)
	Acknowledge  func(context.Context, *mcp.CallToolRequest, AcknowledgeInput) (*mcp.CallToolResult, any, error)
	Reply        func(context.Context, *mcp.CallToolRequest, ReplyRequest) (*mcp.CallToolResult, any, error)
}

func AddTools(server *mcp.Server, handlers ToolHandlers) {
	mcp.AddTool(server, &mcp.Tool{Name: "room_snapshot", Description: "List current Teamup members, channels, channel cohorts and instructions, presence, and this caller's inbox cursor."}, handlers.RoomSnapshot)
	mcp.AddTool(server, &mcp.Tool{Name: "history", Description: "Read bounded Teamup room history. All members may read all channels; channel organizes role and topic context."}, handlers.History)
	mcp.AddTool(server, &mcp.Tool{Name: "inbox", Description: "Read messages explicitly addressed to this Teamup member. Use acknowledge after processing them."}, handlers.Inbox)
	mcp.AddTool(server, &mcp.Tool{Name: "send", Description: "Send a Teamup message with explicit channel, recipients, and normal or priority intent. Offline and paused recipients retain queued messages. Priority tries non-interrupting steering before supported interruption or queueing. Reuse the exact idempotency_key and content after an uncertain tool result. Acceptance is not task completion."}, handlers.Send)
	mcp.AddTool(server, &mcp.Tool{Name: "acknowledge", Description: "Advance this member's addressed-inbox cursor through a processed durable sequence."}, handlers.Acknowledge)
	mcp.AddTool(server, &mcp.Tool{Name: "reply", Description: "Reply to a Teamup message with explicit channel, recipients, normal or priority intent, and a stable idempotency_key."}, handlers.Reply)
}
