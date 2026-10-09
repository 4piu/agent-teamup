// Package codex implements the first Teamup BYOC connector profile.
package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	AdapterID         = "teamup.codex"
	AdapterVersion    = "1"
	SubjectNamespace  = "codex"
	ManagedAdapterID  = "codex-app-server"
	QueueMethodID     = "codex/queue-message"
	SteerMethodID     = "codex/steer"
	StartTurnMethodID = "codex/start-turn"
	threadIDMetaKey   = "threadId"
)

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
type subjectValidator func(string) error

// Connector binds exactly one Codex root thread to one Teamup agent session.
type Connector struct {
	ctx      context.Context
	factory  roomFactory
	validate subjectValidator

	mu        sync.Mutex
	subject   string
	room      Room
	managed   bool
	onboarded bool // managed-only presentation gate
	closed    bool
}

func newConnector(ctx context.Context, factory roomFactory) *Connector {
	return &Connector{ctx: ctx, factory: factory}
}

func newValidatedConnector(ctx context.Context, validate subjectValidator, factory roomFactory) *Connector {
	return &Connector{ctx: ctx, factory: factory, validate: validate}
}

// NewServer constructs the profile's stdio-compatible MCP server.
func (connector *Connector) NewServer() *mcp.Server {
	instructions := "Teamup is a local chatroom. Recipients are explicit; delivery success is native queue acceptance, not task completion. Any room tool safely attaches this Codex thread when the SessionStart hook has not already done so. Current channel instructions arrive with your first successful room-tool result."
	if connector.managed {
		instructions = "Teamup is a project chatroom. Recipients are explicit; delivery success is native queue acceptance, not task completion. A read-only Teamup tool safely attaches this Codex thread when the SessionStart hook has not already done so; call status or room_snapshot before mutating chat state."
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "teamup-codex", Version: AdapterVersion}, &mcp.ServerOptions{
		Instructions: instructions,
		Capabilities: &mcp.ServerCapabilities{},
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "attach",
		Description: "Attach this exact Codex root thread to its Teamup room. Normally invoked by the trusted SessionStart hook; room tools can safely attach on first use if the hook raced MCP startup.",
	}, connector.attach)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "status",
		Description: "Attach on first use if necessary, then report the Teamup identity bound to this exact Codex root thread.",
	}, connector.status)
	connectorchat.AddTools(server, connectorchat.ToolHandlers{
		RoomSnapshot: connector.roomSnapshot, History: connector.history, Inbox: connector.inbox,
		Send: connector.send, Acknowledge: connector.acknowledge, Leave: connector.leave,
	})
	return server
}

type attachInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical Codex root thread UUID"`
	Source        string `json:"source" jsonschema:"Codex SessionStart source"`
}

type attachOutput struct {
	Attached       bool          `json:"attached"`
	MemberID       string        `json:"member_id"`
	AuthorityEpoch int64         `json:"authority_epoch"`
	NativeSubject  string        `json:"native_subject"`
	ChannelIDs     []string      `json:"channel_ids"`
	Instructions   []Instruction `json:"instructions"`
}

func (connector *Connector) attach(ctx context.Context, request *mcp.CallToolRequest, input attachInput) (*mcp.CallToolResult, attachOutput, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, attachOutput{}, err
	}
	asserted, err := canonicalThreadID(input.NativeSubject)
	if err != nil || asserted != input.NativeSubject {
		return nil, attachOutput{}, errors.New("native_subject must be a canonical Codex thread UUID")
	}
	if trusted != asserted {
		return nil, attachOutput{}, errors.New("native_subject does not match Codex-owned thread metadata")
	}
	if input.Source == "" || strings.TrimSpace(input.Source) != input.Source || len(input.Source) > 64 {
		return nil, attachOutput{}, errors.New("invalid SessionStart source")
	}

	room, err := connector.bindTrusted(trusted)
	if err != nil {
		return nil, attachOutput{}, err
	}
	attachment := room.Attachment()
	if room, ok := room.(chatRoom); ok && connector.managed {
		attachment = room.attachmentAndAcknowledgeInstructions()
	}
	connector.markOnboarded()
	return nil, attachOutput{
		Attached: true, MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch, NativeSubject: attachment.NativeSubject,
		ChannelIDs:   append([]string(nil), attachment.ChannelIDs...),
		Instructions: append([]Instruction(nil), attachment.Instructions...),
	}, nil
}

type statusInput struct{}

type statusOutput struct {
	Attached           bool          `json:"attached"`
	Connected          bool          `json:"connected"`
	MemberID           string        `json:"member_id,omitempty"`
	AuthorityEpoch     int64         `json:"authority_epoch,omitempty"`
	NativeSubject      string        `json:"native_subject,omitempty"`
	InstructionUpdates []Instruction `json:"instruction_updates,omitempty"`
}

func (connector *Connector) status(ctx context.Context, request *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, statusOutput, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, statusOutput{}, err
	}
	room, err := connector.bindTrusted(trusted)
	if err != nil {
		return nil, statusOutput{}, err
	}
	connected := true
	if connectedRoom, ok := room.(chatRoom); ok {
		_ = connectedRoom.ensureConnected(ctx)
		connected = connectedRoom.isConnected()
	}
	attachment := room.Attachment()
	updates := takeUpdates(room)
	connector.markOnboarded()
	return nil, statusOutput{
		Attached: true, Connected: connected, MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch, NativeSubject: attachment.NativeSubject,
		InstructionUpdates: updates,
	}, nil
}

func (connector *Connector) roomSnapshot(ctx context.Context, request *mcp.CallToolRequest, _ emptyInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request, true)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.snapshot(ctx)
	decorateUpdates(room, value, err)
	connector.markOnboardedAfterRead(err)
	return nil, value, err
}

func (connector *Connector) history(ctx context.Context, request *mcp.CallToolRequest, input historyRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request, true)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.history(ctx, input, false)
	decorateUpdates(room, value, err)
	connector.markOnboardedAfterRead(err)
	return nil, value, err
}

func (connector *Connector) inbox(ctx context.Context, request *mcp.CallToolRequest, input inboxRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request, true)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.history(ctx, historyRequest{
		AfterSequence: input.AfterSequence, AtOrBeforeSequence: input.AtOrBeforeSequence, Limit: input.Limit,
	}, true)
	decorateUpdates(room, value, err)
	connector.markOnboardedAfterRead(err)
	return nil, value, err
}

func (connector *Connector) send(ctx context.Context, request *mcp.CallToolRequest, input sendRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request, false)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.send(ctx, input)
	decorateUpdates(room, value, err)
	return nil, value, err
}

func (connector *Connector) acknowledge(ctx context.Context, request *mcp.CallToolRequest, input acknowledgeInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundChatRoom(request, false)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.acknowledge(ctx, input.ThroughSequence)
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

func (connector *Connector) boundChatRoom(request *mcp.CallToolRequest, attachIfMissing bool) (chatRoom, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, err
	}
	var room Room
	if attachIfMissing || !connector.managed {
		room, err = connector.bindTrusted(trusted)
		if err != nil {
			return nil, err
		}
	} else {
		connector.mu.Lock()
		if connector.closed {
			connector.mu.Unlock()
			return nil, errors.New("Codex connector is closed")
		}
		if connector.subject != "" && connector.subject != trusted {
			connector.mu.Unlock()
			return nil, errors.New("Codex-owned thread metadata conflicts with the bound identity")
		}
		room = connector.room
		onboarded := connector.onboarded
		connector.mu.Unlock()
		if room == nil {
			return nil, errors.New("this Codex thread is not attached; call Teamup status or room_snapshot before mutating chat state")
		}
		if !onboarded {
			return nil, errors.New("Teamup onboarding is not complete; wait for status or a read-only Teamup call to succeed before mutating chat state")
		}
	}
	chat, ok := room.(chatRoom)
	if !ok {
		return nil, errors.New("the attached Teamup room does not provide chat tools")
	}
	return chat, nil
}

func (connector *Connector) bindTrusted(trusted string) (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.closed {
		return nil, errors.New("Codex connector is closed")
	}
	if connector.subject != "" && connector.subject != trusted {
		return nil, errors.New("Codex-owned thread metadata conflicts with the bound identity")
	}
	if connector.room != nil {
		return connector.room, nil
	}
	if connector.validate != nil {
		if err := connector.validate(trusted); err != nil {
			return nil, fmt.Errorf("validate Codex root thread: %w", err)
		}
	}
	room, err := connector.factory(connector.ctx, trusted)
	if err != nil {
		return nil, fmt.Errorf("attach Teamup room: %w", err)
	}
	connector.subject = trusted
	connector.room = room
	connector.onboarded = false
	return room, nil
}

func (connector *Connector) markOnboarded() {
	connector.mu.Lock()
	if connector.managed && !connector.closed && connector.room != nil {
		connector.onboarded = true
	}
	connector.mu.Unlock()
}

func (connector *Connector) markOnboardedAfterRead(err error) {
	if err == nil {
		connector.markOnboarded()
	}
}

func trustedThreadID(request *mcp.CallToolRequest) (string, error) {
	if request == nil || request.Params == nil {
		return "", errors.New("missing Codex-owned tool metadata")
	}
	raw, ok := request.Params.Meta[threadIDMetaKey]
	if !ok {
		return "", errors.New("missing Codex-owned thread metadata")
	}
	value, ok := raw.(string)
	if !ok {
		return "", errors.New("invalid Codex-owned thread metadata")
	}
	canonical, err := canonicalThreadID(value)
	if err != nil || canonical != value {
		return "", errors.New("Codex-owned thread metadata is not a canonical UUID")
	}
	return canonical, nil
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
	connector.closed = true
	connector.room = nil
	connector.onboarded = false
	connector.mu.Unlock()
	if room == nil {
		return nil
	}
	return room.Close(ctx)
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

// RunMCP serves the Codex connector over the supplied stdio streams.
func RunMCP(ctx context.Context, stdin io.Reader, stdout io.Writer, codexBinary, expectedRoomID string) error {
	if err := identity.Validate(expectedRoomID, "prj"); err != nil {
		return fmt.Errorf("Codex connector requires a valid installed Teamup room ID: %w", err)
	}
	if err := verifyCodexRoomIntent(ctx, expectedRoomID); err != nil {
		return err
	}
	router := newBYOCRouter(ctx, validateCodexRootThread,
		func(setup, lifetime context.Context, subject string) (pushRoom, error) {
			return newPreparedRoom(setup, lifetime, subject, codexBinary, expectedRoomID)
		}, func(ctx context.Context, subject, key string) (localroom.JoinResult, error) {
			return enrollCodex(ctx, subject, key, expectedRoomID)
		})
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
		defer cancel()
		_ = router.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{
		Reader: io.NopCloser(stdin), Writer: nopWriteCloser{stdout}, MaxLineLength: 1 << 20,
	}
	return router.NewServer().Run(ctx, transport)
}

// RunManagedMCP serves a manager-owned Codex connector with an additional
// binding-scoped native delivery driver. The ordinary BYOC entry point never
// receives these values and continues to advertise queue only.
func RunManagedMCP(ctx context.Context, stdin io.Reader, stdout io.Writer, codexBinary, bindingID, driverSocket string) error {
	profile := managedBootstrapProfile()
	connector := newValidatedConnector(ctx, validateCodexRootThread, func(ctx context.Context, subject string) (Room, error) {
		driver, err := NewManagedDriverClient(driverSocket, bindingID, subject)
		if err != nil {
			return nil, err
		}
		return newLocalRoomWithManagedDriverAndProfile(ctx, subject, codexBinary, driver, profile)
	})
	connector.managed = true
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), localRequestTimeout)
		defer cancel()
		_ = connector.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{Reader: io.NopCloser(stdin), Writer: nopWriteCloser{stdout}, MaxLineLength: 1 << 20}
	return connector.NewServer().Run(ctx, transport)
}

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{
		AdapterID: ManagedAdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: "Managed Codex conversation",
	}
}
