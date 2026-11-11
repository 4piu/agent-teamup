// Package codex implements the first Teamup BYOC connector profile.
package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/managedlink"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	AdapterID        = "teamup.codex"
	AdapterVersion   = "1"
	SubjectNamespace = "codex"
	ManagedAdapterID = "codex-app-server"
	threadIDMetaKey  = "threadId"
)

// Room is the project chat session owned by this MCP process.
type Room interface {
	Attachment() Attachment
	Close(context.Context) error
}

type chatRoom interface {
	Room
	connectorchat.RoomAdminRoom
	ensureConnected(context.Context) error
	isConnected() bool
	send(context.Context, sendRequest) (map[string]any, error)
}

type roomFactory func(context.Context, string) (Room, error)
type subjectValidator func(string) error

// Connector binds exactly one Codex root thread to one Teamup agent session.
type Connector struct {
	ctx      context.Context
	factory  roomFactory
	validate subjectValidator

	mu        connectorchat.BindingMutex
	subject   string
	room      Room
	managed   bool
	onboarded bool // managed-only presentation gate
	closed    bool
	presentMu sync.Mutex
	settings  func(context.Context) (settings.Settings, error)
}

func newConnector(ctx context.Context, factory roomFactory) *Connector {
	return &Connector{ctx: ctx, factory: factory}
}

func newValidatedConnector(ctx context.Context, validate subjectValidator, factory roomFactory) *Connector {
	return &Connector{ctx: ctx, factory: factory, validate: validate}
}

// NewServer constructs the profile's stdio-compatible MCP server.
func (connector *Connector) NewServer() *mcp.Server {
	instructions := "Teamup is a local chatroom. Send returns at durable admission. Whole-message presentation marks Seen. Any room tool safely attaches this Codex thread when the SessionStart hook has not already done so. Channel instruction changes arrive with successful room-tool results where they fit."
	if connector.managed {
		instructions = "Teamup is a project chatroom. Send returns at durable admission. Whole-message presentation marks Seen. Call status or a read-only Teamup tool before mutating chat state. Channel instruction changes arrive with successful room-tool results where they fit."
	}
	implementation := codexMCPImplementation()
	server := mcp.NewServer(&implementation, &mcp.ServerOptions{
		Instructions: instructions,
		Capabilities: &mcp.ServerCapabilities{},
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "attach",
		Description: "Attach this exact Codex root thread to its Teamup room. Normally invoked by the trusted SessionStart hook; room tools can safely attach on first use if the hook raced MCP startup.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in attachInput) (*mcp.CallToolResult, any, error) {
		result, value, err := connector.attach(ctx, req, in)
		if result != nil || err != nil {
			return result, nil, err
		}
		return nil, value, nil
	})
	mcp.AddTool(server, &mcp.Tool{Name: sessionEventTool, Description: sessionEventDescription}, connector.sessionEvent)
	publishSessionEventBounds(server)
	connectorchat.AddCheckedTool(server, &mcp.Tool{
		Name:        "status",
		Description: "Attach on first use if necessary, then report the Teamup identity bound to this exact Codex root thread.",
	}, connector.status)
	connectorchat.AddMailboxTools(server, connectorchat.MailboxToolHandlers{
		RoomSnapshot: connector.roomSnapshot, ReadInstructions: connector.readInstructions,
		History: connector.history, Inbox: connector.inbox, Message: connector.message,
		Send: connector.send, Leave: connector.leave,
		ReactAdd: connector.reactAdd, ReactRemove: connector.reactRemove, Reactions: connector.reactions,
		QuestionSubmit: connector.questionSubmit, QuestionWithdraw: connector.questionWithdraw, QuestionBatches: connector.questionBatches,
	})
	connectorchat.AddRoomAdminTools(server, connector.roomAdmin)
	return server
}

type attachInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical Codex root thread UUID"`
	Source        string `json:"source" jsonschema:"Codex SessionStart source"`
}

type attachOutput struct {
	Attached         bool                            `json:"attached"`
	MemberID         string                          `json:"member_id"`
	AuthorityEpoch   int64                           `json:"authority_epoch"`
	NativeSubject    string                          `json:"native_subject"`
	RoomInstructions *connectorchat.RoomInstructions `json:"room_instructions,omitempty"`
	Guidance         string                          `json:"guidance,omitempty"`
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

	var p connectorchat.MailboxPresentation
	room, err := connector.bindTrusted(trusted)
	if err != nil {
		return nil, attachOutput{}, err
	}
	attachment := room.Attachment()
	value := attachOutput{Attached: true, MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch, NativeSubject: attachment.NativeSubject}
	if connector.managed {
		_, p, err = connector.boundReceiptPresentation(ctx, request, room)
		if err != nil {
			return nil, value, err
		}
		policyRoom, ok := room.(roomPolicyRoom)
		if !ok {
			return nil, value, errors.New("managed Codex room does not provide room policy")
		}
		connector.presentMu.Lock()
		defer connector.presentMu.Unlock()
		pending := policyRoom.PendingRoomInstructions()
		connector.mu.Lock()
		initial := !connector.onboarded
		connector.mu.Unlock()
		if pending == nil && initial {
			current := policyRoom.CurrentRoomInstructions()
			if current == nil {
				return nil, value, errors.New("managed Codex room omitted current room policy")
			}
			pending = &connectorchat.PresentedRoomInstructions{Instructions: current.Clone(), SessionGeneration: policyRoom.SessionGeneration()}
		}
		if pending != nil {
			value.RoomInstructions = &pending.Instructions
			if pending.Instructions.Revision > 0 {
				value.Guidance = connectorchat.RoomPolicyGuidance
			}
		}
		base, err := connectorchat.RenderMailboxReceipt(value, p)
		if err != nil {
			return nil, value, err
		}
		result, _, err := connectorchat.MailboxMCPText(base.Text)
		if err != nil {
			return nil, value, err
		}
		policyRoom.ConsumePresentedRoomInstructions(pending)
		connector.markOnboarded()
		return result, value, nil
	}
	connector.markOnboarded()
	return nil, value, nil
}

type statusInput struct{}

type statusOutput struct {
	Attached       bool   `json:"attached"`
	Connected      bool   `json:"connected"`
	MemberID       string `json:"member_id,omitempty"`
	AuthorityEpoch int64  `json:"authority_epoch,omitempty"`
	NativeSubject  string `json:"native_subject,omitempty"`
}

func (connector *Connector) status(ctx context.Context, request *mcp.CallToolRequest, input statusInput) (*mcp.CallToolResult, any, error) {
	return connectorchat.RunStatus(ctx, func(ctx context.Context, bound *connectorchat.StatusBound) (*mcp.CallToolResult, any, error) {
		return connector.statusCall(ctx, bound, request, input)
	})
}

func (connector *Connector) statusCall(ctx context.Context, bound *connectorchat.StatusBound, request *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, any, error) {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return nil, nil, err
	}
	room, err := connector.bindTrustedContext(ctx, trusted)
	if err != nil {
		return nil, nil, err
	}
	if err := bound.Connected(ctx, room); err != nil {
		return nil, nil, err
	}
	connected := true
	if connectedRoom, ok := room.(chatRoom); ok {
		if err := connectedRoom.ensureConnected(ctx); err != nil {
			return nil, nil, err
		}
		connected = connectedRoom.isConnected()
	}
	ctx, presentation, err := connector.boundReceiptPresentation(ctx, request, room)
	if err != nil {
		return nil, nil, err
	}
	attachment := room.Attachment()
	connector.markOnboarded()
	base, err := renderStatusReceipt(statusOutput{
		Attached: true, Connected: connected, MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch, NativeSubject: attachment.NativeSubject,
	}, room, presentation)
	if err != nil {
		return nil, nil, err
	}
	mailbox, ok := room.(mailboxRoom)
	if !ok {
		return nil, nil, errors.New("attached Codex room does not provide mailbox tools")
	}
	return connector.present(mailbox, base, presentation)
}

func (connector *Connector) roomSnapshot(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.SnapshotRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "room_snapshot", input)
}

func (connector *Connector) history(ctx context.Context, request *mcp.CallToolRequest, input historyRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "history", input)
}

func (connector *Connector) inbox(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.MailboxRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "inbox", input)
}

func (connector *Connector) message(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.MessageRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "message", input)
}

func (connector *Connector) readInstructions(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReadInstructionsRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "read_instructions", input)
}

func (connector *Connector) send(ctx context.Context, request *mcp.CallToolRequest, input sendRequest) (*mcp.CallToolResult, any, error) {
	if err := connectorchat.ValidateSend(input); err != nil {
		return nil, nil, err
	}

	room, err := connector.boundChatRoom(request, false)
	if err != nil {
		return nil, nil, err
	}
	ctx, presentation, err := connector.boundReceiptPresentation(ctx, request, room)
	if err != nil {
		return nil, nil, err
	}
	value, err := room.send(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	return connector.receiptResult(room, value, presentation)
}

// roomAdmin runs one coordinator room-administration tool. Its arguments
// are checked before the room is bound; the core decides who may.
func (connector *Connector) roomAdmin(ctx context.Context, request *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error) {
	if _, err := connectorchat.EncodeRoomAdmin(tool, raw); err != nil {
		return nil, nil, err
	}
	room, err := connector.boundChatRoom(request, false)
	if err != nil {
		return nil, nil, err
	}
	ctx, presentation, err := connector.boundReceiptPresentation(ctx, request, room)
	if err != nil {
		return nil, nil, err
	}
	receipt, err := connectorchat.ExecuteRoomAdmin(ctx, room, tool, raw)
	if err != nil {
		return nil, nil, err
	}
	return connector.receiptResult(room, receipt, presentation)
}

func (connector *Connector) reactAdd(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, connectorchat.ToolReactAdd, input)
}

func (connector *Connector) reactRemove(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReactInput) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, connectorchat.ToolReactRemove, input)
}

func (connector *Connector) reactions(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReactionsRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, connectorchat.ToolReactions, input)
}

func (connector *Connector) questionSubmit(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.QuestionBatchSubmitInput) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, connectorchat.ToolQuestionBatchSubmit, input)
}

func (connector *Connector) questionWithdraw(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.QuestionBatchWithdrawInput) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, connectorchat.ToolQuestionBatchWithdraw, input)
}

func (connector *Connector) questionBatches(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.QuestionBatchesRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, connectorchat.ToolQuestionBatches, input)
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
	return connector.bindTrustedContext(connector.ctx, trusted)
}

func (connector *Connector) bindTrustedContext(ctx context.Context, trusted string) (Room, error) {
	if err := connector.mu.LockContext(ctx); err != nil {
		return nil, err
	}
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
	room, err := connectorchat.AttachWithContext(ctx, connector.ctx, func(setup context.Context) (Room, error) {
		return connector.factory(setup, trusted)
	})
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

// RunManagedMCP joins at process start using only the host's launch identity.
func RunManagedMCP(parent context.Context, stdin io.Reader, stdout io.Writer, launch managedlink.Launch, projectRoot string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	link, err := managedlink.Open(ctx, launch)
	if err != nil {
		return err
	}
	defer link.Close()
	connector := newConnector(ctx, func(ctx context.Context, subject string) (Room, error) {
		return NewManagedLocalRoom(ctx, subject, launch.Member, link, projectRoot)
	})
	connector.managed = true
	connector.subject = launch.Subject
	// Eagerly join while reading MCP input, so EOF also cancels a pending
	// initial attachment. Tool calls serialize with this same binding.
	ready := make(chan error, 1)
	go func() {
		_, err := connector.bindTrusted(launch.Subject)
		ready <- err
		if err != nil {
			cancel()
		}
	}()
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), localRequestTimeout)
		defer stop()
		_ = connector.Close(closeCtx)
	}()
	transport := &mcp.IOTransport{Reader: io.NopCloser(stdin), Writer: nopWriteCloser{stdout}, MaxLineLength: 1 << 20}
	err = connector.NewServer().Run(ctx, transport)
	cancel()
	if startErr := <-ready; startErr != nil && !errors.Is(startErr, context.Canceled) {
		return startErr
	}
	return err
}

func managedBootstrapProfile() connectorchat.Profile {
	return connectorchat.Profile{
		AdapterID: ManagedAdapterID, AdapterVersion: AdapterVersion, SubjectNamespace: SubjectNamespace,
		DisplayPrefix: "Codex", Description: "Managed Codex conversation",
	}
}

const (
	sessionEventTool        = "session_event"
	sessionEventDescription = "Hook entry: records a Codex approval wait and its end for Teamup activity. Not for model use."
)

type sessionEventInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical Codex root thread UUID; must equal the call's trusted thread ID"`
	TurnID        string `json:"turn_id" jsonschema:"Codex turn ID, 1 to 128 bytes"`
	Event         string `json:"event" jsonschema:"permission_request, post_tool_use or stop"`
}

// sessionEventOutput is always {}: Codex reads an mcp_tool hook's result as
// that event's hook output, and anything else shows as a failed hook.
type sessionEventOutput struct{}

// publishSessionEventBounds adds the frozen bounds to the advertised input
// schema (codexwait.yaml). They stay out of the schema the server validates
// with, so the handler answers a bad value with its specified error text.
func publishSessionEventBounds(server *mcp.Server) {
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			result, err := next(ctx, method, request)
			listed, ok := result.(*mcp.ListToolsResult)
			if err != nil || !ok {
				return result, err
			}
			tools := make([]*mcp.Tool, len(listed.Tools))
			for index, tool := range listed.Tools {
				tools[index] = tool
				if tool.Name != sessionEventTool {
					continue
				}
				raw, marshalErr := json.Marshal(tool.InputSchema)
				var schema map[string]any
				if marshalErr != nil || json.Unmarshal(raw, &schema) != nil {
					continue
				}
				properties, _ := schema["properties"].(map[string]any)
				turn, _ := properties["turn_id"].(map[string]any)
				event, _ := properties["event"].(map[string]any)
				if turn == nil || event == nil {
					continue
				}
				turn["minLength"], turn["maxLength"] = 1, 128
				event["enum"] = []string{"permission_request", "post_tool_use", "stop"}
				copied := *tool
				copied.InputSchema = schema
				tools[index] = &copied
			}
			advertised := *listed
			advertised.Tools = tools
			return &advertised, nil
		}
	})
}

// checkSessionEvent validates a hook call against Codex's trusted thread ID.
func checkSessionEvent(request *mcp.CallToolRequest, input sessionEventInput) error {
	trusted, err := trustedThreadID(request)
	if err != nil {
		return err
	}
	if input.NativeSubject != trusted {
		return errors.New("native_subject does not match Codex-owned thread metadata")
	}
	if input.TurnID == "" || len(input.TurnID) > 128 {
		return errors.New("invalid turn_id")
	}
	switch input.Event {
	case "permission_request", "post_tool_use", "stop":
		return nil
	}
	return errors.New("unsupported Codex session event")
}

// sessionEvent: a managed worker runs with approvals off, so its connector
// answers {} and records nothing.
func (connector *Connector) sessionEvent(context.Context, *mcp.CallToolRequest, sessionEventInput) (*mcp.CallToolResult, sessionEventOutput, error) {
	return nil, sessionEventOutput{}, nil
}

// waitRoom is a room that shows an approval wait.
type waitRoom interface {
	sessionEvent(turnID, event string, at time.Time)
}

// sessionEvent records a hook observation for a joined thread in memory and
// answers at once; the room is told afterwards by the room's own loop (CW-10).
// A thread that has not joined, or was dismissed, records nothing.
func (router *byocRouter) sessionEvent(_ context.Context, request *mcp.CallToolRequest, input sessionEventInput) (*mcp.CallToolResult, sessionEventOutput, error) {
	at := time.Now().UTC()
	if err := checkSessionEvent(request, input); err != nil {
		return nil, sessionEventOutput{}, err
	}
	router.mu.Lock()
	var room pushRoom
	if active := router.active; !router.closed && active != nil && active.slot.subject == input.NativeSubject && !active.retired && !active.transient {
		room = active.room
	}
	router.mu.Unlock()
	// A fenced (dismissed or closed) room is not yet retired while its watcher
	// waits for the lock: it still records nothing.
	if room != nil && roomFenceError(room) != nil {
		room = nil
	}
	if waiting, ok := room.(waitRoom); ok {
		waiting.sessionEvent(input.TurnID, input.Event, at)
	}
	return nil, sessionEventOutput{}, nil
}
