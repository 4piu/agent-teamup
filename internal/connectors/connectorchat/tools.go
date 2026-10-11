package connectorchat

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type EmptyInput struct{}

// SnapshotCursor identifies a position in the model-facing projection, not a
// server snapshot reservation. Each page reports whether its room changed.
type SnapshotCursor struct {
	Kind                string `json:"kind" jsonschema:"member or channel; the kind of the last presented item"`
	AfterID             string `json:"after_id" jsonschema:"full ID of the last presented item"`
	ThroughSequence     int64  `json:"through_sequence" jsonschema:"room sequence of the first page"`
	AfterCohortMemberID string `json:"after_cohort_member_id,omitempty" jsonschema:"continue the cohort within after_id; valid only with kind channel"`
}

type SnapshotRequest struct {
	Cursor *SnapshotCursor `json:"cursor,omitempty" jsonschema:"continuation returned by room_snapshot; omit for its first page"`
}

type ReadInstructionsRequest struct {
	ChannelID      string `json:"channel_id,omitempty" jsonschema:"read one whole assigned channel instruction; use its full channel ID"`
	Revision       *int64 `json:"revision,omitempty" jsonschema:"expected revision from an instruction reference; a change or removal is reported explicitly"`
	AfterChannelID string `json:"after_channel_id,omitempty" jsonschema:"continuation for a page of assigned instructions; mutually exclusive with channel_id"`
}

type MessageRequest struct {
	ID string `json:"id" jsonschema:"full msg_ or private ntc_ ID; read this one item whole, including its read state"`
}

type AcknowledgeEntriesInput struct {
	IDs []string `json:"ids" jsonschema:"1 to 100 msg_ or ntc_ IDs actually handled; never a page cursor or a sequence range"`
}

// MailboxToolHandlers is the mailbox tool surface. Adapters register this
// surface only after converting their handlers; none of its requests accepts
// a predecessor cursor acknowledgment or a backward inbox query.
type MailboxToolHandlers struct {
	RoomSnapshot     func(context.Context, *mcp.CallToolRequest, SnapshotRequest) (*mcp.CallToolResult, any, error)
	ReadInstructions func(context.Context, *mcp.CallToolRequest, ReadInstructionsRequest) (*mcp.CallToolResult, any, error)
	History          func(context.Context, *mcp.CallToolRequest, HistoryRequest) (*mcp.CallToolResult, any, error)
	Inbox            func(context.Context, *mcp.CallToolRequest, MailboxRequest) (*mcp.CallToolResult, any, error)
	Message          func(context.Context, *mcp.CallToolRequest, MessageRequest) (*mcp.CallToolResult, any, error)
	Send             func(context.Context, *mcp.CallToolRequest, SendRequest) (*mcp.CallToolResult, any, error)
	Acknowledge      func(context.Context, *mcp.CallToolRequest, AcknowledgeEntriesInput) (*mcp.CallToolResult, any, error)
	Leave            func(context.Context, *mcp.CallToolRequest, LeaveInput) (*mcp.CallToolResult, any, error)
}

// MailboxToolDescription returns the model-facing description of one mailbox
// tool, shared by every adapter that registers these tools.
func MailboxToolDescription(name string) string { return mailboxToolDescriptions[name] }

var mailboxToolDescriptions = map[string]string{
	"room_snapshot":     "List Teamup members then channels in ID order, with presence, cohorts and instruction revision references. Results page by the configured byte budget; follow the returned cursor. Pages can reflect room changes.",
	"read_instructions": "Read assigned channel instructions. Follow after_channel_id for further pages, or use channel_id and its expected revision to read one whole instruction. A changed revision or removal is explicit; instructions are never silently excerpted.",
	"history":           "Read filtered Teamup room history with explicit excerpts and full message IDs. Follow the returned continuation; use message for whole content. Reading history never acknowledges an inbox entry.",
	"inbox":             "Read this member's unread messages and private notices, oldest first. Follow after_sequence for entries withheld by the result budget; optional channel_id excludes notices. Reading never acknowledges. Use message for full content, then acknowledge only IDs actually handled.",
	"message":           "Read one full message or this member's private notice by ID, with current read state. Whole content is returned even above a later-lowered result budget, marked oversized. Reading never acknowledges.",
	"send":              "Send text to explicit Teamup recipients. Returns when the server durably admits it, not when recipients read or act. Offline and paused recipients keep unread entries. Priority requests a separate best-effort wake-up. Reuse the exact idempotency_key and content after an uncertain response. Success is silent; only a definite closing produces a private notice.",
	"acknowledge":       "Acknowledge individual message or private-notice IDs after handling them. Never acknowledge a page cursor, skipped entry or sequence range. Repeating IDs preserves the first acknowledgment; closed and not_found are explicit outcomes, not acknowledgments.",
	"leave":             LeaveDescription,
}

func AddMailboxTools(server *mcp.Server, handlers MailboxToolHandlers) {
	mcp.AddTool(server, &mcp.Tool{Name: "room_snapshot", Description: mailboxToolDescriptions["room_snapshot"]}, handlers.RoomSnapshot)
	mcp.AddTool(server, &mcp.Tool{Name: "read_instructions", Description: mailboxToolDescriptions["read_instructions"]}, handlers.ReadInstructions)
	mcp.AddTool(server, &mcp.Tool{Name: "history", Description: mailboxToolDescriptions["history"]}, handlers.History)
	mcp.AddTool(server, &mcp.Tool{Name: "inbox", Description: mailboxToolDescriptions["inbox"]}, handlers.Inbox)
	mcp.AddTool(server, &mcp.Tool{Name: "message", Description: mailboxToolDescriptions["message"]}, handlers.Message)
	mcp.AddTool(server, &mcp.Tool{Name: "send", Description: mailboxToolDescriptions["send"]}, handlers.Send)
	mcp.AddTool(server, &mcp.Tool{Name: "acknowledge", Description: mailboxToolDescriptions["acknowledge"]}, handlers.Acknowledge)
	if handlers.Leave != nil {
		mcp.AddTool(server, &mcp.Tool{Name: "leave", Description: mailboxToolDescriptions["leave"]}, handlers.Leave)
	}
}

// MailboxMCPText returns a single explicit text block. The typed MCP helper
// otherwise duplicates an output value into text and structuredContent, which
// would count and expose every message body twice. Adapters measure this exact
// result with their encoder before calling this helper.
func MailboxMCPText(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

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
	Leave        func(context.Context, *mcp.CallToolRequest, LeaveInput) (*mcp.CallToolResult, any, error)
}

func AddTools(server *mcp.Server, handlers ToolHandlers) {
	if handlers.Leave != nil {
		mcp.AddTool(server, &mcp.Tool{Name: "leave", Description: LeaveDescription}, handlers.Leave)
	}
	mcp.AddTool(server, &mcp.Tool{Name: "room_snapshot", Description: "List current Teamup members, channels, channel cohorts and instructions, presence, and this caller's inbox cursor."}, handlers.RoomSnapshot)
	mcp.AddTool(server, &mcp.Tool{Name: "history", Description: "Read bounded Teamup room history. All members may read all channels; channel organizes role and topic context."}, handlers.History)
	mcp.AddTool(server, &mcp.Tool{Name: "inbox", Description: "Read messages explicitly addressed to this Teamup member. Use acknowledge after processing them."}, handlers.Inbox)
	mcp.AddTool(server, &mcp.Tool{Name: "send", Description: "Send a Teamup message with explicit channel, recipients, and normal or priority intent. Offline and paused recipients retain queued messages. Priority tries non-interrupting steering before supported interruption or queueing. Reuse the exact idempotency_key and content after an uncertain tool result. Acceptance is not task completion."}, handlers.Send)
	mcp.AddTool(server, &mcp.Tool{Name: "acknowledge", Description: "Advance this member's addressed-inbox cursor through a processed durable sequence."}, handlers.Acknowledge)
}
