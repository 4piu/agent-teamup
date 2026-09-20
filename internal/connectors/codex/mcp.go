// Package codex implements the first Teamup BYOC connector profile.
package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	AdapterID        = "teamup.codex"
	AdapterVersion   = "1"
	SubjectNamespace = "codex/thread-v1"
	QueueMethodID    = "codex/queue-message"
	threadIDMetaKey  = "threadId"
)

// Attachment is the stable Teamup identity created for one native Codex thread.
type Attachment struct {
	MemberID      string        `json:"member_id"`
	NativeSubject string        `json:"native_subject"`
	ChannelIDs    []string      `json:"channel_ids"`
	Instructions  []Instruction `json:"instructions"`
}

type Instruction struct {
	ChannelID string `json:"channel_id"`
	Text      string `json:"text"`
	Revision  int64  `json:"revision"`
	Removed   bool   `json:"removed,omitempty"`
}

// Room is the project chat session owned by this MCP process.
type Room interface {
	Attachment() Attachment
	Close(context.Context) error
}

type chatRoom interface {
	Room
	ensureConnected(context.Context) error
	isConnected() bool
	attachmentAndAcknowledgeInstructions() Attachment
	takeInstructionUpdates() []Instruction
	snapshot(context.Context) (map[string]any, error)
	history(context.Context, historyRequest, bool) (map[string]any, error)
	send(context.Context, sendRequest) (map[string]any, error)
	acknowledge(context.Context, int64) (map[string]any, error)
}

type roomFactory func(context.Context, string) (Room, error)

// Connector binds exactly one Codex root thread to one Teamup agent session.
type Connector struct {
	ctx     context.Context
	factory roomFactory

	mu      sync.Mutex
	subject string
	room    Room
}

func newConnector(ctx context.Context, factory roomFactory) *Connector {
	return &Connector{ctx: ctx, factory: factory}
}

// NewServer constructs the profile's stdio-compatible MCP server.
func (connector *Connector) NewServer() *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "teamup-codex", Version: AdapterVersion}, &mcp.ServerOptions{
		Instructions: "Teamup is a project chatroom. Recipients are explicit; delivery success is native queue acceptance, not task completion.",
		Capabilities: &mcp.ServerCapabilities{},
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "attach",
		Description: "Attach this exact Codex root thread to its project Teamup room. Normally invoked by the trusted SessionStart hook.",
	}, connector.attach)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "status",
		Description: "Report the Teamup identity bound to this exact Codex root thread.",
	}, connector.status)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "room_snapshot",
		Description: "List current Teamup members, channels, channel cohorts and instructions, presence, and this caller's inbox cursor.",
	}, connector.roomSnapshot)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "history",
		Description: "Read bounded Teamup room history. All members may read all channels; channel organizes role and topic context.",
	}, connector.history)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "inbox",
		Description: "Read messages explicitly addressed to this Codex member. Use acknowledge after processing them.",
	}, connector.inbox)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "send",
		Description: "Send an immutable Teamup message with explicit channel, recipients, and delivery method. Choose a stable idempotency_key and reuse it if this tool call has an uncertain result. Successful agent delivery means the selected native acceptance boundary, not task completion.",
	}, connector.send)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "acknowledge",
		Description: "Advance this member's addressed-inbox cursor through a processed durable sequence.",
	}, connector.acknowledge)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "reply",
		Description: "Reply to an existing Teamup message while still explicitly selecting the channel, recipients, a stable idempotency_key, and any agent delivery method.",
	}, connector.reply)
	return server
}

type attachInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical Codex root thread UUID"`
	Source        string `json:"source" jsonschema:"Codex SessionStart source"`
}

type attachOutput struct {
	Attached      bool          `json:"attached"`
	MemberID      string        `json:"member_id"`
	NativeSubject string        `json:"native_subject"`
	ChannelIDs    []string      `json:"channel_ids"`
	Instructions  []Instruction `json:"instructions"`
}

func (connector *Connector) attach(ctx context.Context, request *mcp.CallToolRequest, input attachInput) (*mcp.CallToolResult, attachOutput, error) {
	asserted, err := canonicalThreadID(input.NativeSubject)
	if err != nil || asserted != input.NativeSubject {
		return nil, attachOutput{}, errors.New("native_subject must be a canonical Codex thread UUID")
	}
	trusted, present, err := optionalTrustedThreadID(request)
	if err != nil {
		return nil, attachOutput{}, err
	}
	// Codex omits per-call thread metadata when a local SessionStart MCP hook
	// invokes this tool. Its ${session_id} argument is still supplied by Codex.
	// Normal model-initiated calls carry threadId, so keep the stronger equality
	// check whenever that metadata is available.
	if present && trusted != asserted {
		return nil, attachOutput{}, errors.New("native_subject does not match Codex-owned thread metadata")
	}
	if !validSessionStartSource(input.Source) {
		return nil, attachOutput{}, errors.New("invalid SessionStart source")
	}

	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.subject != "" && connector.subject != asserted {
		return nil, attachOutput{}, errors.New("this MCP process is already bound to another Codex thread")
	}
	if connector.room == nil {
		room, attachErr := connector.factory(connector.ctx, asserted)
		if attachErr != nil {
			return nil, attachOutput{}, fmt.Errorf("attach Teamup room: %w", attachErr)
		}
		connector.subject = asserted
		connector.room = room
	}
	attachment := connector.room.Attachment()
	if room, ok := connector.room.(chatRoom); ok {
		attachment = room.attachmentAndAcknowledgeInstructions()
	}
	return nil, attachOutput{
		Attached: true, MemberID: attachment.MemberID, NativeSubject: attachment.NativeSubject,
		ChannelIDs:   append([]string(nil), attachment.ChannelIDs...),
		Instructions: append([]Instruction(nil), attachment.Instructions...),
	}, nil
}

func validSessionStartSource(source string) bool {
	switch source {
	case "startup", "resume", "clear", "compact":
		return true
	default:
		return false
	}
}

type statusInput struct{}

type statusOutput struct {
	Attached           bool          `json:"attached"`
	Connected          bool          `json:"connected"`
	MemberID           string        `json:"member_id,omitempty"`
	NativeSubject      string        `json:"native_subject,omitempty"`
	DeliveryMethod     string        `json:"delivery_method,omitempty"`
	InstructionUpdates []Instruction `json:"instruction_updates,omitempty"`
}

func (connector *Connector) status(ctx context.Context, request *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, statusOutput, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, statusOutput{}, err
	}
	connector.mu.Lock()
	if connector.subject == "" || connector.room == nil {
		connector.mu.Unlock()
		return nil, statusOutput{}, errors.New("this Codex thread is not attached; run the Teamup SessionStart attach hook")
	}
	if connector.subject != trusted {
		connector.mu.Unlock()
		return nil, statusOutput{}, errors.New("Codex-owned thread metadata conflicts with the bound identity")
	}
	room := connector.room
	connector.mu.Unlock()
	connected := true
	if connectedRoom, ok := room.(chatRoom); ok {
		_ = connectedRoom.ensureConnected(ctx)
		connected = connectedRoom.isConnected()
	}
	attachment := room.Attachment()
	return nil, statusOutput{
		Attached: true, Connected: connected, MemberID: attachment.MemberID, NativeSubject: attachment.NativeSubject,
		DeliveryMethod: QueueMethodID, InstructionUpdates: takeUpdates(room),
	}, nil
}

type emptyInput struct{}

func (connector *Connector) roomSnapshot(ctx context.Context, request *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.snapshot(ctx)
	decorateUpdates(room, value, err)
	return nil, value, err
}

func (connector *Connector) history(ctx context.Context, request *mcp.CallToolRequest, input historyRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.history(ctx, input, false)
	decorateUpdates(room, value, err)
	return nil, value, err
}

type inboxRequest struct {
	AfterSequence      *int64 `json:"after_sequence,omitempty" jsonschema:"read addressed messages after this durable sequence"`
	AtOrBeforeSequence *int64 `json:"at_or_before_sequence,omitempty" jsonschema:"read the newest addressed page at or before this durable sequence"`
	Limit              int    `json:"limit,omitempty" jsonschema:"page size from 1 through 100"`
}

func (connector *Connector) inbox(ctx context.Context, request *mcp.CallToolRequest, input inboxRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.history(ctx, historyRequest{
		AfterSequence: input.AfterSequence, AtOrBeforeSequence: input.AtOrBeforeSequence, Limit: input.Limit,
	}, true)
	decorateUpdates(room, value, err)
	return nil, value, err
}

func (connector *Connector) send(ctx context.Context, request *mcp.CallToolRequest, input sendRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.send(ctx, input)
	decorateUpdates(room, value, err)
	return nil, value, err
}

type acknowledgeInput struct {
	ThroughSequence int64 `json:"through_sequence" jsonschema:"highest addressed message sequence fully processed"`
}

func (connector *Connector) acknowledge(ctx context.Context, request *mcp.CallToolRequest, input acknowledgeInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.acknowledge(ctx, input.ThroughSequence)
	decorateUpdates(room, value, err)
	return nil, value, err
}

func (connector *Connector) reply(ctx context.Context, request *mcp.CallToolRequest, input replyRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request)
	if err != nil {
		return nil, nil, err
	}
	if input.MessageID == "" {
		return nil, nil, errors.New("message_id is required")
	}
	value, err := room.send(ctx, sendRequest{
		IdempotencyKey: input.IdempotencyKey,
		ChannelID:      input.ChannelID, RecipientMemberIDs: input.RecipientMemberIDs,
		Text: input.Text, Format: input.Format, Importance: input.Importance,
		ReplyToMessageID: input.MessageID, CorrelationID: input.CorrelationID,
		AllowOfflineAgent: input.AllowOfflineAgent, Delivery: input.Delivery,
	})
	decorateUpdates(room, value, err)
	return nil, value, err
}

func decorateUpdates(room chatRoom, value map[string]any, err error) {
	if err != nil || value == nil {
		return
	}
	if updates := room.takeInstructionUpdates(); len(updates) > 0 {
		value["instruction_updates"] = updates
	}
}

func takeUpdates(room Room) []Instruction {
	if connected, ok := room.(chatRoom); ok {
		return connected.takeInstructionUpdates()
	}
	return nil
}

func (connector *Connector) boundChatRoom(request *mcp.CallToolRequest) (chatRoom, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, err
	}
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.subject == "" || connector.room == nil {
		return nil, errors.New("this Codex thread is not attached; run the Teamup SessionStart attach hook")
	}
	if connector.subject != trusted {
		return nil, errors.New("Codex-owned thread metadata conflicts with the bound identity")
	}
	room, ok := connector.room.(chatRoom)
	if !ok {
		return nil, errors.New("the attached Teamup room does not provide chat tools")
	}
	return room, nil
}

func trustedThreadID(request *mcp.CallToolRequest) (string, error) {
	value, present, err := optionalTrustedThreadID(request)
	if err != nil {
		return "", err
	}
	if !present {
		return "", errors.New("missing Codex-owned thread metadata")
	}
	return value, nil
}

func optionalTrustedThreadID(request *mcp.CallToolRequest) (string, bool, error) {
	if request == nil || request.Params == nil {
		return "", false, errors.New("missing Codex-owned tool metadata")
	}
	raw, ok := request.Params.Meta[threadIDMetaKey]
	if !ok {
		return "", false, nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", true, errors.New("invalid Codex-owned thread metadata")
	}
	canonical, err := canonicalThreadID(value)
	if err != nil || canonical != value {
		return "", true, errors.New("Codex-owned thread metadata is not a canonical UUID")
	}
	return canonical, true, nil
}

func canonicalThreadID(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// Close releases the Teamup logical session without affecting the Codex
// conversation.
func (connector *Connector) Close(ctx context.Context) error {
	connector.mu.Lock()
	room := connector.room
	connector.room = nil
	connector.mu.Unlock()
	if room == nil {
		return nil
	}
	return room.Close(ctx)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// RunMCP serves the Codex connector over the supplied stdio streams.
func RunMCP(ctx context.Context, stdin io.Reader, stdout io.Writer, codexBinary string) error {
	connector := newConnector(ctx, func(ctx context.Context, subject string) (Room, error) {
		return newLocalRoom(ctx, subject, codexBinary)
	})
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
		defer cancel()
		_ = connector.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(stdin), Writer: nopWriteCloser{stdout}, MaxLineLength: 1 << 20,
	}
	return connector.NewServer().Run(ctx, transport)
}
