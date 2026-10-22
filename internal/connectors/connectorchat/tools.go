package connectorchat

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"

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
	Room           bool   `json:"room,omitempty" jsonschema:"read the whole current room policy only; mutually exclusive with channel_id, revision and after_channel_id"`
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
	ReactAdd         func(context.Context, *mcp.CallToolRequest, ReactInput) (*mcp.CallToolResult, any, error)
	ReactRemove      func(context.Context, *mcp.CallToolRequest, ReactInput) (*mcp.CallToolResult, any, error)
	Reactions        func(context.Context, *mcp.CallToolRequest, ReactionsRequest) (*mcp.CallToolResult, any, error)
	QuestionSubmit   func(context.Context, *mcp.CallToolRequest, QuestionBatchSubmitInput) (*mcp.CallToolResult, any, error)
	QuestionWithdraw func(context.Context, *mcp.CallToolRequest, QuestionBatchWithdrawInput) (*mcp.CallToolResult, any, error)
	QuestionBatches  func(context.Context, *mcp.CallToolRequest, QuestionBatchesRequest) (*mcp.CallToolResult, any, error)
}

// MailboxToolDescription returns the model-facing description of one mailbox
// tool, shared by every adapter that registers these tools.
func MailboxToolDescription(name string) string { return mailboxToolDescriptions[name] }

var mailboxToolDescriptions = map[string]string{
	"room_snapshot":     "List Teamup members then channels in ID order, with presence, cohorts and instruction revision references. A member's presence says whether it is connected; its activity is the last observed state, with observed_at when that was observed (not how long it has lasted) and historical marking an earlier session's observation; unknown without observed_at means nothing was reported yet. runtime summarizes an agent's model, context use, limit windows, branch, running subagents, compaction and title, each with its own observed_at and historical. Results page by the configured byte budget; follow the returned cursor. Pages can reflect room changes.",
	"read_instructions": "Use room:true to read the whole current room policy only (no channel_id, revision or after_channel_id). Otherwise read assigned channel instructions. Follow after_channel_id for further pages, or use channel_id and its expected revision to read one whole instruction. A changed revision or removal is explicit; instructions are never silently excerpted.",
	"history":           "Read filtered Teamup room history with explicit excerpts and full message IDs. Optional query searches words, quoted phrases and trailing-star prefixes; all terms must match (8192 UTF-8 bytes maximum). Matches appear as ⟦text⟧ in a search excerpt. Follow the returned continuation with the same query and filters; use message for whole content. Reading history never acknowledges an inbox entry.",
	"inbox":             "Read this member's unread messages and private notices, oldest first. Follow after_sequence for entries withheld by the result budget; optional channel_id excludes notices. Reading never acknowledges. An item with complete:true already contains its whole body: skip message for it and use message only for incomplete items. After replying or taking the action that handles one or more items, batch-acknowledge exactly those handled IDs in the same model response. Never acknowledge unhandled work.",
	"message":           "Read one full message or this member's private notice by ID, with current read state. Whole content is returned even above a later-lowered result budget, marked oversized. Reading never acknowledges.",
	"send":              "Send text, and optionally files by absolute path (text may then be empty), to explicit Teamup recipients. Returns when the server durably admits it, not when recipients read or act. Offline and paused recipients keep unread entries. priority defaults to normal; urgent requests a separate best-effort wake-up, while low waits for another wake/read or its due reminder. Reuse the exact idempotency_key and content after an uncertain response. Success is silent; only a definite closing produces a private notice. Use acknowledge_ids when replying to items you handled; those IDs are acknowledged only if this send is accepted, atomically with the message. Optional question_batch asks one recipient questions to answer with question_batch_submit; its answers come back to you as an ordinary reply. When you address or refer to a member or channel by @name or #name, add it to mentions with its ID, so that member's Mentions tab finds the message; readers always see the current name.",
	"acknowledge":       "Batch-acknowledge message or private-notice IDs after handling them, in the same model response as the reply or action that handled them. Never acknowledge unhandled work, a page cursor, skipped entry or sequence range. Reading never acknowledges. Repeating IDs preserves the first acknowledgment; closed and not_found are explicit outcomes, not acknowledgments.",
	"leave":             LeaveDescription,
}

func AddMailboxTools(server *mcp.Server, handlers MailboxToolHandlers) {
	mcp.AddTool(server, &mcp.Tool{Name: "room_snapshot", Description: mailboxToolDescriptions["room_snapshot"]}, handlers.RoomSnapshot)
	mcp.AddTool(server, &mcp.Tool{Name: "read_instructions", Description: mailboxToolDescriptions["read_instructions"], InputSchema: ReadInstructionsToolSchema()}, handlers.ReadInstructions)
	mcp.AddTool(server, &mcp.Tool{Name: "history", Description: mailboxToolDescriptions["history"]}, handlers.History)
	mcp.AddTool(server, &mcp.Tool{Name: "inbox", Description: mailboxToolDescriptions["inbox"]}, handlers.Inbox)
	mcp.AddTool(server, &mcp.Tool{Name: "message", Description: mailboxToolDescriptions["message"]}, handlers.Message)
	mcp.AddTool(server, &mcp.Tool{Name: "send", Description: mailboxToolDescriptions["send"], InputSchema: SendToolSchema[SendRequest]()}, handlers.Send)
	mcp.AddTool(server, &mcp.Tool{Name: "acknowledge", Description: mailboxToolDescriptions["acknowledge"]}, handlers.Acknowledge)
	if handlers.Leave != nil {
		mcp.AddTool(server, &mcp.Tool{Name: "leave", Description: mailboxToolDescriptions["leave"]}, handlers.Leave)
	}
	mcp.AddTool(server, &mcp.Tool{Name: ToolReactAdd, Description: reactionDescriptions[ToolReactAdd]}, handlers.ReactAdd)
	mcp.AddTool(server, &mcp.Tool{Name: ToolReactRemove, Description: reactionDescriptions[ToolReactRemove]}, handlers.ReactRemove)
	mcp.AddTool(server, &mcp.Tool{Name: ToolReactions, Description: reactionDescriptions[ToolReactions]}, handlers.Reactions)
	mcp.AddTool(server, &mcp.Tool{Name: ToolQuestionBatchSubmit, Description: questionBatchDescriptions[ToolQuestionBatchSubmit]}, handlers.QuestionSubmit)
	mcp.AddTool(server, &mcp.Tool{Name: ToolQuestionBatchWithdraw, Description: questionBatchDescriptions[ToolQuestionBatchWithdraw]}, handlers.QuestionWithdraw)
	mcp.AddTool(server, &mcp.Tool{Name: ToolQuestionBatches, Description: questionBatchDescriptions[ToolQuestionBatches]}, handlers.QuestionBatches)
}

// MailboxMCPText returns a single explicit text block. The typed MCP helper
// otherwise duplicates an output value into text and structuredContent, which
// would count and expose every message body twice. Adapters measure this exact
// result with their encoder before calling this helper.
func MailboxMCPText(text string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil, nil
}

// ReadInstructionsToolSchema rejects mixed selectors before typed decoding can
// erase explicitly empty fields. All read entry points also validate values.
func ReadInstructionsToolSchema() *jsonschema.Schema {
	schema, err := jsonschema.For[ReadInstructionsRequest](nil)
	if err != nil {
		panic(err)
	}
	var enabled any = true
	schema.Not = &jsonschema.Schema{Required: []string{"room"}, Properties: map[string]*jsonschema.Schema{"room": {Const: &enabled}}, AnyOf: []*jsonschema.Schema{{Required: []string{"channel_id"}}, {Required: []string{"revision"}}, {Required: []string{"after_channel_id"}}}}
	return schema
}
