// Package claude implements managed and project-scoped Claude Code connectors.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/identity"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	AdapterID              = "teamup.claude"
	AdapterVersion         = "1"
	SubjectNamespace       = "claude"
	QueueMethodID          = "claude/queue-message"
	SessionMessageMethodID = "claude/session-message"
	CompatibilityMethodID  = "claude/compatibility-submit"
	closeTimeout           = 10 * time.Second
	// refusalTTL bounds how long a definite enrollment refusal is reused
	// without asking the server again, so lifecycle hooks of an unjoined chat
	// neither error repeatedly nor restart the on-demand server on every event.
	refusalTTL = 30 * time.Second
)

// fencedRoom is the optional localroom signal that a room closed itself after
// a terminal attachment outcome (not enrolled, dismissed, managed).
type fencedRoom interface {
	Fenced() <-chan struct{}
	TerminalCause() error
}

// enrollmentRefusal reports whether err is a definite terminal attachment
// outcome, and explains it for the model and the human.
func enrollmentRefusal(err error) (error, bool) {
	switch {
	case errors.Is(err, localroom.ErrNotEnrolled):
		return fmt.Errorf("this Claude conversation has not joined the Teamup room; call the Teamup join tool with your session_id and a new idempotency_key (or use /teamup-join) (%w)", err), true
	case errors.Is(err, localroom.ErrMemberDismissed):
		return fmt.Errorf("%s (%w)", connectorchat.DismissedMembershipHint, err), true
	case errors.Is(err, connectorchat.ErrPinConflict):
		return err, true
	case errors.Is(err, localroom.ErrManagedOwned):
		return fmt.Errorf("this Claude conversation's Teamup member is under managed control; BYOC tools cannot use it (%w)", err), true
	case errors.Is(err, localroom.ErrReplaced):
		return err, true
	}
	return err, false
}

type Room interface {
	Attachment() connectorchat.Attachment
	EnsureConnected(context.Context) error
	Connected() bool
	Snapshot(context.Context) (map[string]any, error)
	History(context.Context, connectorchat.HistoryRequest, bool) (map[string]any, error)
	Send(context.Context, connectorchat.SendRequest) (map[string]any, error)
	PresentationSettings(context.Context) (settings.Settings, error)
	CommitReadySettings(context.Context) (settings.Settings, error)
	connectorchat.RoomAdminRoom
	connectorchat.RenderedToolRoom
	PendingInstructionUpdates() []connectorchat.Instruction
	ConsumePresentedInstructions([]connectorchat.Instruction) int
	CurrentRoomInstructions() *connectorchat.RoomInstructions
	PendingRoomInstructions() *connectorchat.PresentedRoomInstructions
	ConsumePresentedRoomInstructions(*connectorchat.PresentedRoomInstructions) bool
	ReadRoomInstructions(context.Context) (*connectorchat.PresentedRoomInstructions, error)
	TakeInstructionUpdates() []connectorchat.Instruction
	Close(context.Context) error
}

type RoomFactory func(context.Context, string) (Room, error)

// Connector is intentionally binding-scoped. The manager chooses and fences
// expectedSubject before Claude starts; the model's attach argument is checked
// against that value and is never identity evidence by itself.
type Connector struct {
	ctx             context.Context
	expectedSubject string
	factory         RoomFactory
	// settings supplies the result budgets when no room is attached; nil
	// means the documented defaults. Nothing reads a settings file.
	settings func(context.Context) (settings.Settings, error)
	// presentMu serializes instruction presentation across results.
	presentMu sync.Mutex

	mu             sync.Mutex
	room           Room
	onboarded      bool // managed only: the manager-fenced attach completed
	closed         bool
	stale          bool
	driver         WakeTarget
	idleDriver     *CompatibilityDriver
	deliveryMethod string
	deliver        context.CancelFunc
	deliverWG      sync.WaitGroup
	byoc           bool
	// pumpDone closes when the current pump's goroutine exits. A pump retired
	// by a terminal fence must finish before another may start.
	pumpDone chan struct{}
	// refusal caches a definite enrollment refusal until refusalUntil.
	refusal      error
	refusalUntil time.Time
	// roomStop ends the current room's fence watcher when the room is
	// detached; watchWG tracks those watchers for teardown.
	roomStop chan struct{}
	watchWG  sync.WaitGroup

	// BYOC only: setup is cancelled by Close before it waits for mu, so an
	// in-flight bind cannot hold shutdown behind its network setup. A bound
	// room still lives exactly as long as the connector.
	setupCtx    context.Context
	setupCancel context.CancelFunc
	earlyOnce   sync.Once
	earlyWG     sync.WaitGroup
	diagnostics io.Writer

	// statusMu orders status publications; statusRoom and statusAt are the
	// room and observation time of the last one.
	statusMu   sync.Mutex
	statusRoom Room
	statusAt   time.Time
	// recordError is the last reported unusable-record error, if any.
	recordError string
	// statusError is the last managed status read failure written to
	// diagnostics, so each distinct failure is reported once.
	statusError string
	// runtimeError is the last reported managed runtime problem, so each is
	// reported once.
	runtimeError string
	// statusEvery overrides managedStatusInterval in tests.
	statusEvery time.Duration
	// runtimeRecordError is the same for the runtime record.
	runtimeRecordError string
	// followStop ends the event-record follower; teardown closes it before
	// waiting for watchWG.
	followStop chan struct{}
	// recordRoot is the project whose records the follower publishes.
	recordRoot string
}

func NewManagedConnector(ctx context.Context, expectedSubject string, factory RoomFactory) (*Connector, error) {
	return newManagedConnector(ctx, expectedSubject, factory, nil)
}

func NewManagedConnectorWithDriver(ctx context.Context, expectedSubject string, factory RoomFactory, driver WakeTarget) (*Connector, error) {
	if driver == nil {
		return nil, errors.New("Claude native wake-up driver is required")
	}
	connector, err := newManagedConnector(ctx, expectedSubject, factory, driver)
	if err == nil {
		connector.deliveryMethod = QueueMethodID
	}
	return connector, err
}

// NewBYOCConnector binds a Claude-owned stdio MCP process to the exact native
// session ID supplied by Claude Code in that process's environment.
func NewBYOCConnector(ctx context.Context, expectedSubject string, factory RoomFactory) (*Connector, error) {
	connector, err := newManagedConnector(ctx, expectedSubject, factory, nil)
	if err != nil {
		return nil, err
	}
	connector.enableBYOC()
	return connector, nil
}

func NewBYOCConnectorWithCompatibility(ctx context.Context, expectedSubject string, factory RoomFactory, driver *CompatibilityDriver) (*Connector, error) {
	if driver == nil || driver.sessionID != expectedSubject || !driver.waitIdle {
		return nil, errors.New("Claude compatibility driver must match the fenced native session")
	}
	connector, err := newManagedConnector(ctx, expectedSubject, factory, driver)
	if err != nil {
		return nil, err
	}
	connector.enableBYOC()
	connector.idleDriver = driver
	connector.deliveryMethod = CompatibilityMethodID
	return connector, nil
}

func NewBYOCConnectorWithSessionMessage(ctx context.Context, expectedSubject string, factory RoomFactory, driver *CompatibilityDriver) (*Connector, error) {
	if driver == nil || driver.sessionID != expectedSubject || driver.waitIdle {
		return nil, errors.New("Claude session-message driver must match the fenced native session")
	}
	connector, err := newManagedConnector(ctx, expectedSubject, factory, driver)
	if err != nil {
		return nil, err
	}
	connector.enableBYOC()
	connector.idleDriver = driver
	connector.deliveryMethod = SessionMessageMethodID
	return connector, nil
}

func (connector *Connector) enableBYOC() {
	connector.byoc = true
	connector.setupCtx, connector.setupCancel = context.WithCancel(connector.ctx)
	connector.diagnostics = os.Stderr
}

// factoryContext is the context a room is built and lives under. Managed
// connectors keep the manager-owned lifecycle context unchanged.
func (connector *Connector) factoryContext() context.Context {
	if connector.setupCtx != nil {
		return connector.setupCtx
	}
	return connector.ctx
}

func newManagedConnector(ctx context.Context, expectedSubject string, factory RoomFactory, driver WakeTarget) (*Connector, error) {
	canonical, err := canonicalSubject(expectedSubject)
	if err != nil || canonical != expectedSubject || factory == nil {
		return nil, errors.New("canonical manager-fenced Claude session and room factory are required")
	}
	return &Connector{ctx: ctx, expectedSubject: expectedSubject, factory: factory, driver: driver}, nil
}

func (connector *Connector) NewServer() *mcp.Server {
	instructions := "Teamup is a project chatroom. This managed Claude session must call attach with the session UUID supplied by its manager before using room tools. Recipients and channel are explicit; messages have urgent, normal or low intent."
	attachDescription := "Attach this manager-fenced Claude session to its exact Teamup member."
	statusDescription := "Report this managed Claude session's Teamup attachment and connectivity."
	if connector.byoc {
		instructions = "Teamup is a local chatroom. This connector is bound to the Claude-owned session ID in its process environment. Current channel instructions arrive with your first Teamup tool result. Recipients and channel are explicit; messages have urgent, normal or low intent."
		switch connector.deliveryMethod {
		case SessionMessageMethodID:
			instructions += " Teamup wakes this session with a one-line unread summary as a native session message; read your inbox with the Teamup tools."
		case CompatibilityMethodID:
			instructions += " This explicitly selected compatibility profile types a one-line unread summary into the terminal only while Claude is idle; read your inbox with the Teamup tools."
		default:
			instructions += " This pull-only profile is not woken; each prompt shows the unread summary when mail is waiting."
		}
		attachDescription = "Attach the Claude-owned session represented by this MCP process to its exact Teamup member. native_subject may be omitted because Claude supplies it out of band."
		statusDescription = "Attach on first use if necessary, then report this Claude session's Teamup identity and connectivity."
	}
	options := &mcp.ServerOptions{
		Instructions: instructions,
		Capabilities: &mcp.ServerCapabilities{},
	}
	// Temporary (P1b): no attachment at MCP initialization. Early binding
	// enrolled every fresh chat, including one immediately abandoned by an
	// in-process /resume; the owner chose deliberate enrollment instead. The
	// BYOC redesign (P3) decides how enrolled conversations reattach;
	// startEarlyBind/earlyBind stay unwired until then.
	server := mcp.NewServer(&claudeImplementation, options)
	mcp.AddTool(server, &mcp.Tool{Name: "attach", Description: attachDescription}, connector.attach)
	mcp.AddTool(server, &mcp.Tool{Name: "status", Description: statusDescription}, connector.status)
	if connector.byoc {
		mcp.AddTool(server, &mcp.Tool{Name: "session_check", Description: "Verify a Claude SessionStart transition against this MCP process identity. A mismatch detaches and fails closed; it never rebinds automatically."}, connector.sessionCheck)
		mcp.AddTool(server, &mcp.Tool{Name: "session_event", Description: "Record one Claude root-session lifecycle event for Teamup availability. Calls for subagents are ignored."}, connector.sessionEvent)
	}
	connectorchat.AddMailboxTools(server, connectorchat.MailboxToolHandlers{
		RoomSnapshot: connector.roomSnapshot, ReadInstructions: connector.readInstructions, History: connector.history,
		Inbox: connector.inbox, Message: connector.message, Send: connector.send, Acknowledge: connector.acknowledge,
		Leave: connector.leave, ReactAdd: connector.reactAdd, ReactRemove: connector.reactRemove, Reactions: connector.reactions,
		QuestionSubmit: connector.questionSubmit, QuestionWithdraw: connector.questionWithdraw, QuestionBatches: connector.questionBatches,
	})
	connectorchat.AddRoomAdminTools(server, connector.roomAdmin)
	return server
}

type attachInput struct {
	NativeSubject *string `json:"native_subject,omitempty" jsonschema:"exact Claude session UUID; optional only for BYOC because Claude supplies it in the MCP process environment"`
}

// attachOutput is identity only. Channels page through room_snapshot, and
// instructions reach the model through the size-gated decoration.
type attachOutput struct {
	RoomInstructions *connectorchat.RoomInstructions `json:"room_instructions"`
	Guidance         string                          `json:"guidance,omitempty"`
	Attached         bool                            `json:"attached"`
	MemberID         string                          `json:"member_id"`
	AuthorityEpoch   int64                           `json:"authority_epoch"`
	NativeSubject    string                          `json:"native_subject"`
}

func (connector *Connector) attach(ctx context.Context, request *mcp.CallToolRequest, input attachInput) (*mcp.CallToolResult, any, error) {
	asserted := ""
	if input.NativeSubject != nil {
		asserted = *input.NativeSubject
	}
	if connector.byoc && asserted == "" {
		asserted = connector.expectedSubject
	}
	canonical, err := canonicalSubject(asserted)
	if err != nil || canonical != asserted || asserted != connector.expectedSubject {
		return nil, nil, errors.New("native_subject does not match this Claude session")
	}
	room, err := connector.bind()
	if err != nil {
		return nil, nil, err
	}
	attachment := room.Attachment()
	if attachment.NativeSubject != connector.expectedSubject || attachment.MemberID == "" {
		return nil, nil, errors.New("Teamup room returned mismatched Claude identity")
	}
	if err = connector.startDeliveries(room); err != nil {
		return nil, nil, connector.abandonUnpumped(room, err)
	}
	readySettings, err := connector.commitReadyAttachment(ctx, room)
	if err != nil {
		return nil, nil, err
	}
	// Close or a conversation switch may have detached the room meanwhile;
	// both end this process's attachment.
	connector.mu.Lock()
	current := !connector.closed && !connector.stale && connector.room == room
	connector.mu.Unlock()
	if !current {
		return nil, nil, errors.New("Teamup room was detached before it could be used")
	}
	policy := room.CurrentRoomInstructions()
	guidance := ""
	if policy != nil && policy.Revision > 0 {
		guidance = roomMemoryGuidance
	}
	return connector.receiptResultWithSettings(ctx, request, room, attachOutput{
		RoomInstructions: policy, Guidance: guidance,
		Attached: true, MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch, NativeSubject: attachment.NativeSubject,
	}, func() (settings.Settings, error) { return readySettings, nil })
}

type statusInput struct{}
type statusOutput struct {
	Attached       bool           `json:"attached"`
	Connected      bool           `json:"connected"`
	MemberID       string         `json:"member_id,omitempty"`
	AuthorityEpoch int64          `json:"authority_epoch,omitempty"`
	NativeSubject  string         `json:"native_subject,omitempty"`
	Member         map[string]any `json:"member,omitempty"`
}

func (connector *Connector) status(ctx context.Context, request *mcp.CallToolRequest, _ statusInput) (*mcp.CallToolResult, any, error) {
	room, err := connector.boundRoom()
	if connector.byoc {
		room, err = connector.roomForTool()
	}
	if err != nil {
		if connector.byoc {
			return nil, nil, err
		}
		return connector.receiptResult(ctx, request, nil, statusOutput{Attached: false})
	}
	_ = room.EnsureConnected(ctx)
	attachment := room.Attachment()
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	snapshot, snapshotErr := room.Snapshot(ctx)
	if snapshotErr != nil {
		return nil, nil, snapshotErr
	}
	var member map[string]any
	if members, ok := snapshot["members"].([]any); ok {
		for _, value := range members {
			if current, ok := value.(map[string]any); ok && current["id"] == attachment.MemberID {
				member = current
				break
			}
		}
	}
	return connector.receiptResultWithSettings(ctx, request, room, statusOutput{
		Attached:       true,
		Connected:      room.Connected(),
		MemberID:       attachment.MemberID,
		AuthorityEpoch: attachment.AuthorityEpoch,
		NativeSubject:  attachment.NativeSubject,
		Member:         member,
	}, resolveSettings)
}

// receiptResult presents a structured tool result whole as one text block,
// with the room's pending instruction changes where they fit. Exactly the
// changes it presented stop being pending. A nil room adds no changes.
func (connector *Connector) receiptResult(ctx context.Context, request *mcp.CallToolRequest, room Room, value any) (*mcp.CallToolResult, any, error) {
	return connector.receiptResultWithSettings(ctx, request, room, value, nil)
}

func (connector *Connector) receiptResultWithSettings(ctx context.Context, request *mcp.CallToolRequest, room Room, value any, resolve func() (settings.Settings, error)) (*mcp.CallToolResult, any, error) {
	policy, err := connector.projectSettings(ctx)
	if resolve != nil {
		policy, err = resolve()
	} else if room != nil {
		policy, err = room.PresentationSettings(ctx)
	}
	if err != nil {
		return nil, nil, err
	}
	presentation := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, claudeImplementation)}
	rendered, err := connectorchat.RenderMailboxReceipt(value, presentation)
	if err != nil {
		return nil, nil, err
	}
	if _, status := value.(statusOutput); connector.byoc && status {
		rendered, err = appendOwnStatusProblems(rendered, room, presentation)
		if err != nil {
			return nil, nil, err
		}
	}
	if room != nil {
		if initial, ok := value.(attachOutput); ok && initial.RoomInstructions != nil {
			if pending := room.PendingRoomInstructions(); pending != nil && pending.Instructions.Equal(*initial.RoomInstructions) {
				rendered.PresentedRoomInstructions = pending
			}
		}
		if rendered, err = connector.present(room, rendered, presentation); err != nil {
			return nil, nil, err
		}
	}
	return connectorchat.MailboxMCPText(rendered.Text)
}

// present adds the room's pending instruction changes that fit and consumes
// exactly those. The copy, the pure decoration and the selective consume
// share one critical section, so concurrent results never present the same
// change twice. Settings, network reads and base rendering stay outside it.
func (connector *Connector) present(room Room, rendered connectorchat.RenderedMailbox, presentation connectorchat.MailboxPresentation) (connectorchat.RenderedMailbox, error) {
	connector.presentMu.Lock()
	defer connector.presentMu.Unlock()
	if cause := fenceCause(room); cause != nil {
		if explained, refused := enrollmentRefusal(cause); refused {
			return connectorchat.RenderedMailbox{}, explained
		}
		return connectorchat.RenderedMailbox{}, cause
	}
	decorated := rendered
	var err error
	if !rendered.RoomPolicyRead && rendered.PresentedRoomInstructions == nil {
		decorated, err = connectorchat.DecorateRoomInstructions(rendered, room.PendingRoomInstructions(), presentation)
	}
	if err == nil && !rendered.RoomPolicyRead {
		decorated, err = connectorchat.DecorateMailboxInstructions(decorated, room.PendingInstructionUpdates(), presentation)
	}
	if err == nil && !rendered.RoomPolicyRead {
		decorated, err = connectorchat.DecorateBuildNotice(decorated, room, presentation)
	}
	if err != nil {
		return connectorchat.RenderedMailbox{}, err
	}
	if len(decorated.PresentedInstructions) > 0 {
		room.ConsumePresentedInstructions(decorated.PresentedInstructions)
	}
	room.ConsumePresentedRoomInstructions(decorated.PresentedRoomInstructions)
	connectorchat.ConsumePresentedBuildNotice(room, decorated.PresentedBuildNotice)
	if cause := fenceCause(room); cause != nil {
		if explained, refused := enrollmentRefusal(cause); refused {
			return connectorchat.RenderedMailbox{}, explained
		}
		return connectorchat.RenderedMailbox{}, cause
	}
	return decorated, nil
}

type sessionCheckInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical session UUID supplied by Claude SessionStart hook input"`
}

type sessionCheckOutput struct {
	Matched       bool   `json:"matched"`
	NativeSubject string `json:"native_subject"`
}

func (connector *Connector) sessionCheck(ctx context.Context, _ *mcp.CallToolRequest, input sessionCheckInput) (*mcp.CallToolResult, sessionCheckOutput, error) {
	if err := connector.verifyNativeSubject(ctx, input.NativeSubject); err != nil {
		return nil, sessionCheckOutput{}, err
	}
	return nil, sessionCheckOutput{Matched: true, NativeSubject: input.NativeSubject}, nil
}

type sessionEventInput struct {
	NativeSubject string `json:"native_subject" jsonschema:"canonical session UUID supplied by Claude hook input"`
	Event         string `json:"event" jsonschema:"Teamup-owned Claude lifecycle event name"`
	AgentID       string `json:"agent_id,omitempty" jsonschema:"Claude subagent ID when this event originated inside a subagent"`
	Error         string `json:"error,omitempty" jsonschema:"structured Claude StopFailure error type"`
	Prompt        string `json:"prompt,omitempty" jsonschema:"ignored; accepted from hooks installed by earlier versions"`
}

type sessionEventOutput struct {
	Observed bool `json:"observed"`
	Root     bool `json:"root"`
}

func (connector *Connector) sessionEvent(ctx context.Context, _ *mcp.CallToolRequest, input sessionEventInput) (*mcp.CallToolResult, sessionEventOutput, error) {
	if err := connector.verifyNativeSubject(ctx, input.NativeSubject); err != nil {
		return nil, sessionEventOutput{}, err
	}
	if input.AgentID != "" {
		return nil, sessionEventOutput{Observed: false, Root: false}, nil
	}
	status, err := claudeEventStatus(input.Event, input.Error)
	if err != nil {
		return nil, sessionEventOutput{}, err
	}
	if connector.idleDriver != nil {
		connector.idleDriver.SetIdle(status.Status == "idle")
	}
	room, err := connector.bind()
	if _, refused := enrollmentRefusal(err); refused {
		// A lifecycle hook of a conversation that has not joined (or was
		// dismissed) is not an error: Claude must not report a hook failure on
		// every event. Ordinary room tools carry the explanation instead.
		return nil, sessionEventOutput{Observed: false, Root: true}, nil
	}
	if err != nil {
		return nil, sessionEventOutput{}, err
	}
	// Compatibility delivery must become live when the lifecycle hook creates
	// the room, even if Claude has not called an ordinary Teamup tool yet. A
	// hook reply is not shown to the model, so it must not consume the queued
	// initial instructions meant for the first ordinary tool result.
	if connector.idleDriver != nil {
		if err := connector.startDeliveries(room); err != nil {
			return nil, sessionEventOutput{}, connector.abandonUnpumped(room, err)
		}
	}
	if err := connector.publishNewerStatus(ctx, room, status); err != nil {
		return nil, sessionEventOutput{}, err
	}
	if input.Event == "user_prompt_submit" {
		if result := promptMailboxContext(ctx, room); result != nil {
			return result, sessionEventOutput{Observed: true, Root: true}, nil
		}
	}
	return nil, sessionEventOutput{Observed: true, Root: true}, nil
}

// promptMailboxContext adds the unread summary line to a submitted prompt.
// Claude reads an mcp_tool hook's text result like command-hook stdout, so a
// lone hookSpecificOutput object becomes additionalContext. The summary is a
// passive read: it fetches no content and acknowledges nothing. Any failure
// or an empty mailbox adds nothing, so the hook never fails Claude's prompt.
func promptMailboxContext(ctx context.Context, room any) *mcp.CallToolResult {
	reader, ok := room.(interface {
		MailboxSummary(context.Context) (connectorchat.MailboxSummary, error)
	})
	if !ok {
		return nil
	}
	summary, err := reader.MailboxSummary(ctx)
	if err != nil || summary.UnreadTotal == 0 {
		return nil
	}
	encoded, err := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "UserPromptSubmit", "additionalContext": connectorchat.FormatMailboxSummary(summary),
	}})
	if err != nil {
		return nil
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(encoded)}}}
}

func claudeEventStatus(event, failure string) (localroom.AgentStatus, error) {
	return claudeEventStatusAt(event, failure, time.Now().UTC())
}

// claudeEventStatusAt maps one Claude lifecycle event, observed at the given
// time, to its activity.
func claudeEventStatusAt(event, failure string, observed time.Time) (localroom.AgentStatus, error) {
	observed = observed.UTC()
	status := localroom.AgentStatus{Status: "busy", ObservedAt: &observed}
	switch event {
	// pre_tool_use marks work that resumes after a Stop another hook blocked;
	// the time before that continuation's first tool still reads as idle.
	case "user_prompt_submit", "pre_tool_use", "post_tool_use", "post_tool_use_failure", "permission_denied":
		if failure != "" {
			return localroom.AgentStatus{}, errors.New("non-failure Claude event cannot contain an error type")
		}
	case "permission_request":
		if failure != "" {
			return localroom.AgentStatus{}, errors.New("permission request cannot contain an error type")
		}
		status.Reason = &connectorchat.Reason{Code: "waiting_for_user", Summary: "Waiting in its own app."}
	case "stop":
		if failure != "" {
			return localroom.AgentStatus{}, errors.New("stop cannot contain an error type")
		}
		status.Status = "idle"
	case "stop_failure":
		return claudeFailureStatusAt(failure, observed)
	default:
		return localroom.AgentStatus{}, errors.New("unsupported Claude session event")
	}
	return status, nil
}
func claudeFailureStatusAt(failure string, observed time.Time) (localroom.AgentStatus, error) {
	observed = observed.UTC()
	status := localroom.AgentStatus{Status: "unavailable", ObservedAt: &observed, Reason: &connectorchat.Reason{}}
	switch failure {
	case "rate_limit":
		status.Reason.Code, status.Reason.Summary = "rate_limited", "Claude reported a rate limit."
	case "authentication_failed", "oauth_org_not_allowed", "cloud_credential_error":
		status.Reason.Code, status.Reason.Summary = "authentication_required", "Claude authentication is unavailable."
	case "account_on_hold":
		status.Reason.Code, status.Reason.Summary = "account_unavailable", "Claude reported that the account is on hold."
	case "billing_error":
		status.Reason.Code, status.Reason.Summary = "billing_error", "Claude reported a billing error."
	case "model_not_found":
		status.Reason.Code, status.Reason.Summary = "model_unavailable", "Claude reported that the selected model is unavailable."
	case "overloaded", "server_error":
		status.Reason.Code, status.Reason.Summary = "provider_unavailable", "Claude reported a provider-side availability failure."
	case "invalid_request", "max_output_tokens":
		status.Status = "idle"
		status.Reason.Code, status.Reason.Summary = "turn_failed", "Claude ended the turn without completing it."
	case "unknown":
		status.Status = "unknown"
		status.Reason.Code, status.Reason.Summary = "unknown_failure", "Claude reported an unclassified turn failure."
	default:
		return localroom.AgentStatus{}, errors.New("unsupported Claude StopFailure error type")
	}
	return status, nil
}

func (connector *Connector) verifyNativeSubject(ctx context.Context, subject string) error {
	canonical, err := canonicalSubject(subject)
	if err != nil || canonical != subject {
		return errors.New("native_subject must be a canonical Claude session UUID")
	}
	if subject == connector.expectedSubject {
		return nil
	}
	teardownCtx, cancel := context.WithTimeout(ctx, closeTimeout)
	defer cancel()
	mismatch := errors.New("Claude changed conversations inside the running MCP process; reload Teamup MCP or restart Claude before using room tools")
	if err := connector.teardown(teardownCtx, true); err != nil {
		return fmt.Errorf("%w; cleanup of the previous attachment was incomplete: %v", mismatch, err)
	}
	return mismatch
}

func (connector *Connector) startDeliveries(room Room) error {
	if connector.driver == nil {
		return nil
	}
	source, ok := room.(wakeSource)
	if !ok {
		return errNoWakeSource
	}
	target := connector.driver
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.closed {
		return errors.New("managed Claude connector is closed")
	}
	if connector.room != room || connector.stale {
		return errors.New("Teamup room was detached before native delivery started")
	}
	if connector.deliver != nil {
		return nil
	}
	if connector.pumpDone != nil {
		select {
		case <-connector.pumpDone:
		default:
			return errors.New("the previous Teamup delivery is still stopping; try again shortly")
		}
	}
	deliveryCtx, cancel := context.WithCancel(connector.ctx)
	pumpDone := make(chan struct{})
	connector.deliver = cancel
	connector.pumpDone = pumpDone
	connector.deliverWG.Add(1)
	status, reportsStatus := target.(statusSource)
	go func() {
		defer connector.deliverWG.Done()
		defer close(pumpDone)
		// The status read lives exactly as long as this pump: it ends on
		// detach or fence, and when the wake pump itself returns.
		statusCtx, stopStatus := context.WithCancel(deliveryCtx)
		var statusDone sync.WaitGroup
		if reportsStatus {
			statusDone.Add(1)
			go func() {
				defer statusDone.Done()
				connector.followManagedStatus(statusCtx, room, status)
			}()
		}
		runWakes(deliveryCtx, source, target, connector.diagnostics)
		stopStatus()
		statusDone.Wait()
	}()
	return nil
}

// statusSource reads the managed controller's activity and its stream's
// runtime (DriverClient.Status).
type statusSource interface {
	Status(context.Context) (managedStatus, error)
}

// managedStatusInterval paces the managed Claude activity read.
//
// Decision: ask the manager's controller for its activity every 5 s while
// the room is attached. Serves: room status for managed Claude workers,
// which run without hooks and showed only "unknown" (owner, 2026-10-14).
// Evidence: the controller already tracks every delivery's lifecycle, and
// its driver socket answers one request per connection, so a push on change
// would need a new long-lived channel. Alternatives: a push channel (new
// protocol surface); hooks (disabled for managed workers by design). Cost:
// one local socket request per 5 s per managed Claude worker, and busy/idle
// shown up to 5 s late.
const managedStatusInterval = 5 * time.Second

// followManagedStatus publishes the controller's activity until ctx ends.
// The controller's own "unknown" (before init, after its stream ended) is a
// dated observation and is published. A failed read is lost evidence: per
// spec 05 the last observation stays displayed with its age, so nothing is
// published and the failure is reported once. An answer that arrives after
// detach or fence is dropped, so it never reaches a replacement room.
func (connector *Connector) followManagedStatus(ctx context.Context, room Room, source statusSource) {
	every := managedStatusInterval
	if connector.statusEvery > 0 {
		every = connector.statusEvery
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		readCtx, cancel := context.WithTimeout(ctx, every)
		status, err := source.Status(readCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		connector.reportStatusError(err)
		if err != nil {
			timer.Reset(every)
			continue
		}
		connector.mu.Lock()
		current := connector.room == room && !connector.stale && !connector.closed
		connector.mu.Unlock()
		if !current {
			return
		}
		publishCtx, cancelPublish := context.WithTimeout(connectorchat.Passive(ctx), every)
		_ = connector.publishNewerStatus(publishCtx, room, status.Activity)
		// The room merges only items newer than its cache, so a repeated
		// read re-dates nothing; a dropped item never blocks the others.
		problem := status.Dropped
		if updater, ok := room.(interface {
			UpdateRuntime(context.Context, connectorchat.RuntimePatch) error
		}); ok && !status.Runtime.Empty() {
			problem = errors.Join(problem, updater.UpdateRuntime(publishCtx, status.Runtime))
		}
		connector.reportRuntimeProblem(problem)
		cancelPublish()
		timer.Reset(every)
	}
}

// reportStatusError writes a failed managed status read to diagnostics once,
// until a read succeeds again.
func (connector *Connector) reportStatusError(err error) {
	message := ""
	if err != nil {
		message = err.Error()
	}
	connector.statusMu.Lock()
	changed := message != connector.statusError
	connector.statusError = message
	connector.statusMu.Unlock()
	if changed && message != "" && connector.diagnostics != nil {
		fmt.Fprintf(connector.diagnostics, "teamup: managed Claude status unavailable: %s\n", message)
	}
}

// reportRuntimeProblem writes a dropped or refused managed runtime to
// diagnostics once per distinct problem; the activity is unaffected. A read
// with no problem clears it, so the same problem recurring is written again.
func (connector *Connector) reportRuntimeProblem(err error) {
	if err == nil {
		connector.statusMu.Lock()
		connector.runtimeError = ""
		connector.statusMu.Unlock()
		return
	}
	connector.statusMu.Lock()
	changed := err.Error() != connector.runtimeError
	connector.runtimeError = err.Error()
	connector.statusMu.Unlock()
	if changed && connector.diagnostics != nil {
		fmt.Fprintf(connector.diagnostics, "teamup: managed Claude runtime not published: %s\n", err)
	}
}

// retireFenced retires a room that fenced itself after a terminal attachment
// outcome, whether or not it has a pump, so the next use re-asks the server
// (and reports the refusal) instead of using a dead room. The pump drains
// through deliverWG; startDeliveries refuses a new pump until it has exited.
func (connector *Connector) retireFenced(room Room, cause error) {
	connector.mu.Lock()
	if connector.room != room {
		connector.mu.Unlock()
		return
	}
	if cause == nil {
		cause = errors.New("Teamup room was closed")
	}
	deliver, _ := connector.detachFencedLocked(room, cause)
	connector.mu.Unlock()
	connector.finishRetire(room, deliver)
}

func (connector *Connector) roomSnapshot(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.SnapshotRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "room_snapshot", input)
}

func (connector *Connector) readInstructions(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.ReadInstructionsRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "read_instructions", input)
}

func (connector *Connector) history(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.HistoryRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "history", input)
}

func (connector *Connector) inbox(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.MailboxRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "inbox", input)
}

func (connector *Connector) message(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.MessageRequest) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "message", input)
}

func (connector *Connector) send(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.SendRequest) (*mcp.CallToolResult, any, error) {
	room, err := connector.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	value, err := room.Send(ctx, input)
	if err != nil {
		return nil, nil, err
	}
	return connector.receiptResultWithSettings(ctx, request, room, value, resolveSettings)
}

func (connector *Connector) acknowledge(ctx context.Context, request *mcp.CallToolRequest, input connectorchat.AcknowledgeEntriesInput) (*mcp.CallToolResult, any, error) {
	return connector.mailboxEntry(ctx, request, "acknowledge", input)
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

// roomAdmin runs one coordinator room-administration tool. Its arguments
// are checked before the room is acquired; the core decides who may.
func (connector *Connector) roomAdmin(ctx context.Context, request *mcp.CallToolRequest, tool string, raw []byte) (*mcp.CallToolResult, any, error) {
	if _, err := connectorchat.EncodeRoomAdmin(tool, raw); err != nil {
		return nil, nil, err
	}
	room, err := connector.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	presentation := connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes), EncodedSize: connectorchat.MailboxMCPTextSizer(request, claudeImplementation)}
	if tool == connectorchat.ToolWorkerConversation {
		ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
		rendered, renderErr := connectorchat.ExecuteWorkerConversationTool(ctx, room, raw, presentation)
		if renderErr != nil {
			return nil, nil, renderErr
		}
		if rendered, renderErr = connector.present(room, rendered, presentation); renderErr != nil {
			return nil, nil, renderErr
		}
		return connectorchat.MailboxMCPText(rendered.Text)
	}
	ctx, resolveSettings := connectorchat.BindOperationSettings(ctx, room)
	receipt, err := connectorchat.ExecuteRoomAdmin(ctx, room, tool, raw)
	if err != nil {
		return nil, nil, err
	}
	if resolveSettings != nil {
		policy, err = resolveSettings()
		if err != nil {
			return nil, nil, err
		}
		presentation.MaxBytes = int(policy.MaxToolResultBytes)
		presentation.ExcerptBytes = int(policy.ExcerptBytes)
	}
	rendered, err := connectorchat.RenderMailboxReceipt(receipt, presentation)
	if err != nil {
		return nil, nil, err
	}
	if rendered, err = connector.present(room, rendered, presentation); err != nil {
		return nil, nil, err
	}
	return connectorchat.MailboxMCPText(rendered.Text)
}

// mailboxEntry runs every rendered tool through the shared renderers. Invalid input is refused before the room is acquired.
// The result is one text block measured as the MCP result that carries it.
func (connector *Connector) mailboxEntry(ctx context.Context, request *mcp.CallToolRequest, method string, input any) (*mcp.CallToolResult, any, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return nil, nil, err
	}
	if err := connectorchat.ValidateRenderedTool(method, raw); err != nil {
		return nil, nil, err
	}
	room, err := connector.roomForTool()
	if err != nil {
		return nil, nil, err
	}
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return nil, nil, err
	}
	// Acknowledging renders only its receipt: it needs no names, so it makes
	// no snapshot read.
	snapshot := map[string]any{}
	if method != "acknowledge" {
		if snapshot, err = room.Snapshot(ctx); err != nil {
			return nil, nil, err
		}
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy, connectorchat.MailboxMCPTextSizer(request, claudeImplementation))
	if err != nil {
		return nil, nil, err
	}
	ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
	rendered, err := connectorchat.ExecuteRenderedTool(ctx, room, method, raw, presentation)
	if err != nil {
		return nil, nil, err
	}
	if rendered, err = connector.present(room, rendered, presentation); err != nil {
		return nil, nil, err
	}
	connectorchat.ReportMailboxSeen(ctx, room, rendered)
	return connectorchat.MailboxMCPText(rendered.Text)
}

func (connector *Connector) projectSettings(ctx context.Context) (settings.Settings, error) {
	if connector.settings != nil {
		return connector.settings(ctx)
	}
	return defaultProjectSettings(ctx)
}

// defaultProjectSettings is the policy used when no room is attached: the
// documented defaults. It reads no file. An attached room's snapshot, which
// config.changed refreshes, supplies the serving settings.
var defaultProjectSettings = func(context.Context) (settings.Settings, error) {
	return settings.Defaults(), nil
}

// claudeImplementation identifies the Claude MCP servers; result sizing
// measures it as the SDK adds it to each tool result.
var claudeImplementation = mcp.Implementation{Name: "teamup-claude", Version: AdapterVersion}

func (connector *Connector) bind() (Room, error) {
	return connector.bindIntent(false)
}

// bindIntent binds like bind. A passive bind only finds a running server and
// never starts one: it is the background reattach, not a use.
func (connector *Connector) bindIntent(passive bool) (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.closed {
		return nil, errors.New("managed Claude connector is closed")
	}
	if connector.stale {
		return nil, errors.New("Claude conversation changed; reload Teamup MCP or restart Claude")
	}
	if connector.room != nil {
		if fenced := fenceCause(connector.room); fenced != nil {
			room := connector.room
			deliver, explained := connector.detachFencedLocked(room, fenced)
			connector.watchWG.Add(1)
			go func() {
				defer connector.watchWG.Done()
				connector.finishRetire(room, deliver)
			}()
			return nil, explained
		}
		return connector.room, nil
	}
	if connector.refusal != nil && (connector.refusalUntil.IsZero() || time.Now().Before(connector.refusalUntil)) {
		return nil, connector.refusal
	}
	roomCtx := connectorchat.RefreshPinContext(connector.factoryContext())
	if passive {
		roomCtx = connectorchat.Passive(roomCtx)
	}
	room, err := connector.factory(roomCtx, connector.expectedSubject)
	if explained, refused := enrollmentRefusal(err); refused {
		connector.refusal, connector.refusalUntil = explained, time.Now().Add(refusalTTL)
		if errors.Is(err, localroom.ErrMemberDismissed) || errors.Is(err, localroom.ErrReplaced) || errors.Is(err, connectorchat.ErrPinConflict) {
			connector.refusalUntil = time.Time{}
		}
		return nil, explained
	}
	if err != nil {
		return nil, err
	}
	connector.refusal = nil
	if room == nil {
		return nil, errors.New("Teamup room factory returned no room")
	}
	attachment := room.Attachment()
	if attachment.NativeSubject != connector.expectedSubject || attachment.MemberID == "" {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = room.Close(closeCtx)
		return nil, errors.New("Teamup room returned mismatched Claude identity")
	}
	if err := connectorchat.ObservePinnedAttachment(roomCtx, connectorchat.PinnedMember{MemberID: attachment.MemberID, AuthorityEpoch: attachment.AuthorityEpoch}); err != nil {
		connector.refusal, connector.refusalUntil = err, time.Time{}
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		return nil, errors.Join(err, room.Close(closeCtx))
	}
	connector.room = room
	connector.watchFence(room)
	return room, nil
}

// fenceCause reports a room that has fenced itself (nil if not fenced or not
// a fencing room). A fenced room is never reused or reported ready.
func fenceCause(room Room) error {
	fenced, ok := room.(fencedRoom)
	if !ok {
		return nil
	}
	select {
	case <-fenced.Fenced():
		if cause := fenced.TerminalCause(); cause != nil {
			return cause
		}
		return errors.New("Teamup room was closed")
	default:
		return nil
	}
}

// watchFence runs for the attachment's lifetime, independent of any pump:
// when the room fences itself it is retired. Callers hold mu.
func (connector *Connector) watchFence(room Room) {
	fenced, ok := room.(fencedRoom)
	if !ok {
		return
	}
	stop := make(chan struct{})
	connector.roomStop = stop
	connector.watchWG.Add(1)
	go func() {
		defer connector.watchWG.Done()
		select {
		case <-stop:
		case <-fenced.Fenced():
			connector.retireFenced(room, fenced.TerminalCause())
		}
	}()
}

// detachFencedLocked detaches room if it is still current, stops its watcher,
// caches the explained refusal and returns the pump cancel to call outside mu.
func (connector *Connector) detachFencedLocked(room Room, cause error) (context.CancelFunc, error) {
	explained, refused := enrollmentRefusal(cause)
	// An old room's callback may report its own failure, but it never changes
	// the current attachment's state or cache.
	if connector.room != room {
		return nil, explained
	}
	if refused {
		connector.refusal, connector.refusalUntil = explained, time.Now().Add(refusalTTL)
		if errors.Is(cause, localroom.ErrMemberDismissed) || errors.Is(cause, localroom.ErrReplaced) || errors.Is(cause, connectorchat.ErrPinConflict) {
			connector.refusalUntil = time.Time{}
		}
	}
	deliver := connector.deliver
	connector.room = nil
	connector.deliver = nil
	connector.onboarded = false
	if connector.roomStop != nil {
		close(connector.roomStop)
		connector.roomStop = nil
	}
	return deliver, explained
}

// finishRetire cancels the retired room's pump and closes the room under its
// own bound, outside mu. It never waits on deliverWG.
func (connector *Connector) finishRetire(room Room, deliver context.CancelFunc) {
	if deliver != nil {
		deliver()
	}
	cleanupCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	err := room.Close(cleanupCtx)
	cancel()
	if err != nil && connector.diagnostics != nil {
		_, _ = fmt.Fprintf(connector.diagnostics, "teamup: cleanup after the Teamup room closed itself failed: %s\n", strings.Join(strings.Fields(err.Error()), " "))
	}
}

// abandonUnpumped detaches and closes a new attachment whose required pump
// failed to start, unless another path has since installed its pump, so the
// core never holds presence for an attachment that cannot deliver. It keeps
// the original error and reports a cleanup failure with it.
func (connector *Connector) abandonUnpumped(room Room, cause error) error {
	connector.mu.Lock()
	detach := connector.room == room && connector.deliver == nil
	if detach {
		connector.room = nil
		connector.onboarded = false
		if connector.roomStop != nil {
			close(connector.roomStop)
			connector.roomStop = nil
		}
	}
	connector.mu.Unlock()
	if !detach {
		return cause
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	if err := room.Close(closeCtx); err != nil {
		return errors.Join(cause, fmt.Errorf("closing the undeliverable Teamup attachment failed: %w", err))
	}
	return cause
}

// clearRefusal drops a cached enrollment refusal, after an explicit join.
func (connector *Connector) clearRefusal() {
	connector.mu.Lock()
	connector.refusal = nil
	connector.mu.Unlock()
}

// hasRoom reports whether this connector currently holds an attachment.
func (connector *Connector) hasRoom() bool {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	return connector.room != nil
}

func (connector *Connector) boundRoom() (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.stale {
		return nil, errors.New("Claude conversation changed; reload Teamup MCP or restart Claude")
	}
	if connector.room == nil {
		return nil, errors.New("managed Claude session is not attached")
	}
	return connector.room, nil
}

func (connector *Connector) onboardedRoom() (Room, error) {
	connector.mu.Lock()
	defer connector.mu.Unlock()
	if connector.stale {
		return nil, errors.New("Claude conversation changed; reload Teamup MCP or restart Claude")
	}
	if connector.room == nil || !connector.onboarded {
		return nil, errors.New("Teamup onboarding is not complete; call attach first")
	}
	return connector.room, nil
}

// readyBYOC returns the live room with the profile's pump started, binding on
// first use if the early bind has not. It is idempotent: bind and
// startDeliveries reuse an existing room and pump. It does not acknowledge
// initial instructions: they stay queued, so the first successful room-tool
// result presents them through decorate.
type readyAttachment struct {
	room     Room
	settings settings.Settings
}

func (connector *Connector) readyBYOC() (Room, error) {
	ready, err := connector.readyBYOCIntent(connector.ctx, false, false)
	return ready.room, err
}

func (connector *Connector) readyBYOCWithSettings(ctx context.Context) (readyAttachment, error) {
	return connector.readyBYOCIntent(ctx, false, true)
}

// readyBYOCPassive makes the joined member available without a room call. It
// never starts the server and never enrolls: an unjoined conversation is
// refused with ErrNotEnrolled.
func (connector *Connector) readyBYOCPassive() (Room, error) {
	ready, err := connector.readyBYOCIntent(connector.ctx, true, true)
	return ready.room, err
}

func (connector *Connector) readyBYOCIntent(ctx context.Context, passive, captureSettings bool) (readyAttachment, error) {
	fresh := !connector.hasRoom()
	room, err := connector.bindIntent(passive)
	if err != nil {
		return readyAttachment{}, err
	}
	if err = connector.startDeliveries(room); err != nil {
		return readyAttachment{}, connector.abandonUnpumped(room, err)
	}
	var readySettings settings.Settings
	if captureSettings {
		readySettings, err = connector.commitReadyAttachment(ctx, room)
	} else {
		err = connector.commitAttachment(room)
	}
	if err != nil {
		return readyAttachment{}, err
	}
	if fresh {
		connector.publishRecordsNow()
	}
	return readyAttachment{room: room, settings: readySettings}, nil
}

// commitAttachment confirms room is still this connector's live room. The
// actual foreground operation remains responsible for reconnecting and
// recording the generation that served it.
func (connector *Connector) commitAttachment(room Room) error {
	connector.mu.Lock()
	if connector.closed || connector.stale || connector.room != room {
		connector.mu.Unlock()
		return errors.New("Teamup room was detached before it could be used")
	}
	if cause := fenceCause(room); cause != nil {
		deliver, explained := connector.detachFencedLocked(room, cause)
		connector.mu.Unlock()
		connector.finishRetire(room, deliver)
		return explained
	}
	connector.mu.Unlock()
	return nil
}

// commitReadyAttachment adds an attempt-bound settings capture for operations
// whose success itself promises a ready attachment (attach, join and passive
// reattach). It performs no network request under the connector or room lock.
func (connector *Connector) commitReadyAttachment(ctx context.Context, room Room) (settings.Settings, error) {
	connector.mu.Lock()
	if connector.closed || connector.stale || connector.room != room {
		connector.mu.Unlock()
		return settings.Settings{}, errors.New("Teamup room was detached before it could be used")
	}
	if cause := fenceCause(room); cause != nil {
		deliver, explained := connector.detachFencedLocked(room, cause)
		connector.mu.Unlock()
		connector.finishRetire(room, deliver)
		return settings.Settings{}, explained
	}
	defer connector.mu.Unlock()
	readySettings, err := room.CommitReadySettings(ctx)
	if err != nil {
		return settings.Settings{}, err
	}
	if !connector.byoc {
		connector.onboarded = true
	}
	return readySettings, nil
}

// startEarlyBind makes one asynchronous attempt to bind this BYOC process when
// MCP initialization completes, so the member is present before first use.
// Admission shares Close's mu/closed fence: no attempt starts after Close.
func (connector *Connector) startEarlyBind() {
	connector.earlyOnce.Do(func() {
		connector.mu.Lock()
		if connector.closed || connector.setupCtx == nil || connector.setupCtx.Err() != nil {
			connector.mu.Unlock()
			return
		}
		connector.earlyWG.Add(1)
		connector.mu.Unlock()
		go func() {
			defer connector.earlyWG.Done()
			connector.earlyBind()
		}()
	})
}

// earlyBind binds and starts the existing delivery pump, which is all a BYOC
// process needs to be ready. It does not consume queued instructions; the
// first room-tool result presents them. On failure the first-use path is
// unchanged; nothing retries in the background.
func (connector *Connector) earlyBind() {
	room, err := connector.bind()
	if err == nil {
		err = connector.startDeliveries(room)
		if err != nil {
			// Do not leave a native route advertised without its pump, but never
			// close a room whose pump another path has since started.
			connector.mu.Lock()
			detach := connector.room == room && connector.deliver == nil
			if detach {
				connector.room = nil
			}
			connector.mu.Unlock()
			if detach {
				closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
				_ = room.Close(closeCtx)
				cancel()
			}
		}
	}
	if err != nil && connector.setupCtx.Err() == nil && connector.diagnostics != nil {
		message := strings.Join(strings.Fields(err.Error()), " ")
		if len(message) > 300 {
			message = message[:300]
		}
		_, _ = fmt.Fprintf(connector.diagnostics, "teamup: Claude startup attach failed; Teamup will attach on first use: %s\n", message)
	}
}

// roomForTool returns the room for a model-facing room tool. A BYOC process
// becomes ready on use (attachment plus its pump) with no read-before-mutate
// gate; a managed process still requires its manager-fenced attach.
func (connector *Connector) roomForTool() (Room, error) {
	if connector.byoc {
		return connector.readyBYOC()
	}
	return connector.onboardedRoom()
}

func canonicalSubject(value string) (string, error) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return "", err
	}
	return parsed.String(), nil
}

func (connector *Connector) Close(ctx context.Context) error {
	return connector.teardown(ctx, false)
}

// teardown retires this process's attachment, for Close or a conversation
// switch. Order matters: cancel setup before taking mu (bind holds mu while
// the factory runs); fence the room before any wait that can time out, so a
// stuck pump can never reopen it; then stop and drain the pump. Room cleanup
// has its own bounded context, so it runs even when ctx has expired. Every
// failure is reported.
func (connector *Connector) teardown(ctx context.Context, stale bool) error {
	if connector.setupCancel != nil {
		connector.setupCancel()
	}
	connector.mu.Lock()
	room := connector.room
	deliver := connector.deliver
	if connector.roomStop != nil {
		close(connector.roomStop)
		connector.roomStop = nil
	}
	if connector.followStop != nil {
		close(connector.followStop)
		connector.followStop = nil
	}
	connector.room = nil
	connector.onboarded = false
	connector.deliver = nil
	if stale {
		connector.stale = true
	} else {
		connector.closed = true
	}
	connector.mu.Unlock()
	var closeErr error
	if room != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		closeErr = room.Close(cleanupCtx)
		cancel()
	}
	if deliver != nil {
		deliver()
	}
	done := make(chan struct{})
	go func() {
		connector.deliverWG.Wait()
		connector.earlyWG.Wait()
		connector.watchWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return closeErr
	case <-ctx.Done():
		return errors.Join(closeErr, fmt.Errorf("Teamup delivery did not stop: %w", ctx.Err()))
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func (connector *Connector) Run(ctx context.Context, input io.Reader, output io.Writer) error {
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), closeTimeout)
		defer cancel()
		_ = connector.Close(closeCtx)
	}()
	// Hook receipts can contain the complete grouped prompt. The SDK explicitly
	// supports an uncapped line; ordinary message validation remains in core.
	transport := &mcp.IOTransport{Reader: io.NopCloser(input), Writer: nopWriteCloser{output}, MaxLineLength: -1}
	return connector.NewServer().Run(ctx, transport)
}

// RunManagedMCP serves the request-local connector process configured by the
// session-manager plugin. It is not a BYOC bootstrap surface.
func RunManagedMCP(ctx context.Context, input io.Reader, output io.Writer, sessionID, bindingID, driverSocket string) error {
	driver, err := NewDriverClient(driverSocket, bindingID, sessionID)
	if err != nil {
		return err
	}
	connector, err := NewManagedConnectorWithDriver(ctx, sessionID, func(factoryCtx context.Context, subject string) (Room, error) {
		managed, err := driver.ManagedBootstrapContext(factoryCtx)
		if err != nil {
			return nil, err
		}
		return NewManagedLocalRoom(factoryCtx, subject, managed)
	}, driver)
	if err != nil {
		return err
	}
	connector.diagnostics = os.Stderr
	return connector.Run(ctx, input, output)
}

// RunBYOCMCP serves the project-scoped connector launched by Claude Code. The
// native identity comes from Claude-owned environment, while the installed
// room ID fences runtime discovery independently of harness working-directory
// metadata.
func RunBYOCMCP(ctx context.Context, input io.Reader, output io.Writer) error {
	sessionID := os.Getenv("CLAUDE_CODE_SESSION_ID")
	expectedRoomID := os.Getenv(expectedRoomEnvironment)
	if err := identity.Validate(expectedRoomID, "prj"); err != nil {
		return fmt.Errorf("Claude connector requires a valid installed Teamup room ID: %w", err)
	}
	canonical, err := canonicalSubject(sessionID)
	if err != nil || canonical != sessionID {
		return errors.New("CLAUDE_CODE_SESSION_ID must be a canonical Claude session UUID")
	}
	workingDirectory, err := os.Getwd()
	if err != nil {
		return err
	}
	workingDirectory, err = filepath.EvalSymlinks(workingDirectory)
	if err != nil {
		return err
	}
	projectRoot, err := verifyClaudeRoomIntent(ctx, workingDirectory, expectedRoomID)
	if err != nil {
		return err
	}
	// P6: the router serves only the current conversation (the startup ID,
	// then the latest accepted SessionStart report), named per call by the
	// required session_id; any other session_id is refused. Native push, when
	// this process has a native route, goes to that conversation only.
	router, err := NewRouter(ctx, sessionID, func(factoryCtx context.Context, subject string) (Room, error) {
		return NewBYOCLocalRoom(factoryCtx, subject, expectedRoomID)
	}, func(enrollCtx context.Context, subject, key string) (localroom.JoinResult, error) {
		return EnrollBYOC(enrollCtx, subject, expectedRoomID, key)
	})
	if err != nil {
		return err
	}
	if push := byocPushFromEnvironment(expectedRoomID); push != nil {
		router.EnablePush(push)
	}
	router.recordRoot = projectRoot
	return router.Run(ctx, input, output)
}

// byocPushFromEnvironment selects this process's native route: the explicitly
// installed tmux compatibility submission, else Claude's session messaging
// socket, else none (pull-only).
func byocPushFromEnvironment(expectedRoomID string) PushConnectorFunc {
	if os.Getenv(compatibilityEnvironment) == "1" {
		if _, err := NewTmuxSubmitterFromEnvironment(os.Getenv); err == nil {
			return func(ctx context.Context, subject string) (*Connector, error) {
				submitter, err := NewTmuxSubmitterFromEnvironment(os.Getenv)
				if err != nil {
					return nil, err
				}
				driver, err := NewCompatibilityDriver(subject, submitter)
				if err != nil {
					return nil, err
				}
				return NewBYOCConnectorWithCompatibility(ctx, subject, func(factoryCtx context.Context, subject string) (Room, error) {
					return NewBYOCCompatibilityLocalRoom(factoryCtx, subject, expectedRoomID)
				}, driver)
			}
		}
	}
	if _, err := NewSocketSubmitterFromEnvironment(os.Getenv); err == nil {
		return func(ctx context.Context, subject string) (*Connector, error) {
			submitter, err := NewSocketSubmitterFromEnvironment(os.Getenv)
			if err != nil {
				return nil, err
			}
			driver, err := NewSessionMessageDriver(subject, submitter)
			if err != nil {
				return nil, err
			}
			return NewBYOCConnectorWithSessionMessage(ctx, subject, func(factoryCtx context.Context, subject string) (Room, error) {
				return NewBYOCSessionMessageLocalRoom(factoryCtx, subject, expectedRoomID)
			}, driver)
		}
	}
	return nil
}

// verifyClaudeRoomIntent returns the project root of the installed room.
func verifyClaudeRoomIntent(ctx context.Context, workingDirectory, expectedRoomID string) (string, error) {
	selected, err := project.Discover(ctx, workingDirectory)
	if err != nil {
		return "", err
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return "", fmt.Errorf("Claude connector is installed for Teamup room %s, but this directory belongs to room %s; reinstall the connector for this room", expectedRoomID, selected.Binding.ProjectID)
	}
	return selected.Root, nil
}
