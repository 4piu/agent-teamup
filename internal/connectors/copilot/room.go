package copilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
	"github.com/4piu/agent-teamup/internal/project"
	"github.com/4piu/agent-teamup/internal/settings"
)

const roomRequestTimeout = 10 * time.Second

type instruction = connectorchat.Instruction
type attachment = connectorchat.Attachment

// copilotRoom adds only Copilot's own behaviour to the shared session engine:
// the bound project root and its room check, native status, the bridge
// result budget, and the bridge's
// mailbox wake-ups. Lease, pin, epoch, generation, reconnect,
// dormant recovery, events and cleanup have one owner: localroom.Room.
type copilotRoom struct {
	*localroom.Room
	subject     string
	projectRoot string

	mu     sync.Mutex
	status nativeStatus

	// publishMu orders status publishes: each one reads the latest
	// observation and hands it to the shared room before the next starts, so
	// an older observation cannot overwrite a newer one.
	publishMu sync.Mutex
}

type nativeStatus struct {
	availability string
	reasonCode   string
	summary      string
	workState    string
	observedAt   time.Time
}

var errCopilotRoomClosed = errors.New("Copilot room is closed")

func newCopilotRoom(parent context.Context, projectRoot, subject, expectedRoomID string) (*copilotRoom, error) {
	return newCopilotRoomWithSetup(parent, parent, projectRoot, subject, expectedRoomID)
}

// The extension-owned hello selects the project root and room. Neither is
// accepted from a model tool argument, and discovery is anchored to that
// root, not the process working directory.
func newCopilotRoomWithSetup(parent, setup context.Context, projectRoot, subject, expectedRoomID string) (*copilotRoom, error) {
	if err := verifyCopilotRoomIntent(setup, projectRoot, expectedRoomID); err != nil {
		return nil, err
	}
	shared, err := localroom.NewWithSetup(parent, setup, localroom.Options{
		ProjectRoot: projectRoot, Profile: copilotBYOCProfile(), Subject: subject, ExpectedRoomID: expectedRoomID,
		RequestTimeout: roomRequestTimeout, NativeSupport: connectorchat.NativeSupport{Queue: true},
		BootstrapStoppingRetry: true,
	})
	if err != nil {
		return nil, err
	}
	return &copilotRoom{Room: shared, subject: subject, projectRoot: projectRoot,
		status: nativeStatus{availability: "unknown", workState: "unknown", observedAt: time.Now().UTC()}}, nil
}

func verifyCopilotRoomIntent(ctx context.Context, projectRoot, expectedRoomID string) error {
	ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	selected, err := project.Discover(ctx, projectRoot)
	if err != nil {
		return fmt.Errorf("discover Copilot Teamup room: %w", err)
	}
	if selected.Binding.ProjectID != expectedRoomID {
		return fmt.Errorf("Copilot connector belongs to Teamup room %s, but this directory resolves to %s; reinstall the connector here", expectedRoomID, selected.Binding.ProjectID)
	}
	return nil
}

// closedErr keeps Copilot's closed sentinel and the room's terminal cause.
func (room *copilotRoom) closedErr() error {
	select {
	case <-room.Fenced():
		return errors.Join(room.TerminalCause(), errCopilotRoomClosed)
	default:
		return nil
	}
}

// Native status: Copilot publishes its own observations through the shared
// room, which repeats the latest one on every heartbeat and reattach. The
// latest observation stays current until the next native signal.

func (room *copilotRoom) observeNativeSignal(ctx context.Context, kind, errorType string, observedAt time.Time) error {
	room.mu.Lock()
	status := room.status
	room.mu.Unlock()
	switch kind {
	case "working":
		if errorType != "" {
			return errors.New("working signal cannot contain an error type")
		}
		status = nativeStatus{availability: "available", workState: "working", observedAt: observedAt.UTC()}
	case "idle":
		if errorType != "" {
			return errors.New("idle signal cannot contain an error type")
		}
		if status.availability != "unavailable" {
			status = nativeStatus{availability: "available", workState: "idle", observedAt: observedAt.UTC()}
		} else {
			// session.idle normally follows session.error and proves only that the
			// failed turn stopped. It does not prove authentication, quota, or a
			// provider limit recovered, so retain the earlier availability evidence.
			status.workState = "idle"
		}
	case "error":
		status = nativeStatus{availability: "unavailable", workState: "unknown", observedAt: observedAt.UTC()}
		switch errorType {
		case "authentication":
			status.reasonCode, status.summary = "authentication_required", "Copilot authentication is required."
		case "authorization":
			status.reasonCode, status.summary = "authorization_required", "Copilot authorization is required."
		case "quota":
			status.reasonCode, status.summary = "quota_exhausted", "Copilot reported that quota is exhausted."
		case "rate_limit":
			status.reasonCode, status.summary = "rate_limited", "Copilot reported a rate limit."
		default:
			return errors.New("unsupported Copilot availability error type")
		}
	default:
		return errors.New("unsupported Copilot native status signal")
	}
	room.mu.Lock()
	if !observedAt.Before(room.status.observedAt) {
		room.status = status
	}
	room.mu.Unlock()
	requestCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), roomRequestTimeout)
	defer cancel()
	room.publishMu.Lock()
	defer room.publishMu.Unlock()
	return room.UpdateStatus(requestCtx, room.agentStatus(time.Now().UTC()))
}

// agentStatus maps the latest native observation to the published status;
// without one it is unknown.
func (room *copilotRoom) agentStatus(now time.Time) localroom.AgentStatus {
	room.mu.Lock()
	status := room.status
	room.mu.Unlock()
	if status.observedAt.IsZero() {
		status = nativeStatus{availability: "unknown", workState: "unknown", observedAt: now}
	}
	activity := "unknown"
	if status.availability == "unavailable" {
		activity = "unavailable"
	} else if status.workState == "working" {
		activity = "busy"
	} else if status.workState == "idle" {
		activity = "idle"
	}
	published := localroom.AgentStatus{Status: activity}
	if status.reasonCode != "" {
		published.Reason = &connectorchat.Reason{Code: status.reasonCode, Summary: status.summary}
	}
	if activity != "unknown" {
		observed := status.observedAt
		published.ObservedAt = &observed
	}
	return published
}

func (room *copilotRoom) refreshContext(ctx context.Context) error {
	return room.RefreshContext(ctx)
}

func (room *copilotRoom) refreshAndAttachment(ctx context.Context) (attachment, error) {
	if err := room.refreshContext(ctx); err != nil {
		return attachment{}, err
	}
	return room.Attachment(), nil
}

type sendInput = connectorchat.SendRequest

// Chat: Copilot keeps its own input validation and messages, then uses the
// shared room for the request.

func (room *copilotRoom) snapshot(ctx context.Context) (map[string]any, error) {
	return room.Snapshot(ctx)
}

func (room *copilotRoom) send(ctx context.Context, input sendInput) (map[string]any, error) {
	if input.IdempotencyKey == "" || input.ChannelID == "" || len(input.RecipientMemberIDs) == 0 || input.Text == "" && len(input.AttachmentPaths) == 0 {
		return nil, errors.New("idempotency_key, channel_id, recipient_member_ids, and text (or attachment_paths) are required")
	}
	if !validIdempotencyKey(input.IdempotencyKey) {
		return nil, errors.New("invalid idempotency_key")
	}
	// Markdown by default, as for the other connectors (owner, 2026-10-13).
	if input.Format == "" {
		input.Format = "text/markdown"
	}
	if input.Format != "text/plain" && input.Format != "text/markdown" {
		return nil, errors.New("format must be text/plain or text/markdown")
	}
	if input.Priority == "" {
		input.Priority = "normal"
	}
	response, err := room.Send(ctx, input)
	if err != nil {
		return nil, err
	}
	if response == nil {
		return nil, errors.New("Teamup API returned an empty message response")
	}
	response["idempotency_key"] = input.IdempotencyKey
	return response, nil
}

// copilotProjectSettings is the policy used before a room is attached: the
// documented defaults. It reads no file. The attached room's snapshot, which
// config.changed refreshes, supplies the serving settings.
var copilotProjectSettings = func(context.Context, string) (settings.Settings, error) {
	return settings.Defaults(), nil
}

// longestFrameID is the longest bridge frame ID, so a response measured with
// it is never smaller than the real one.
var longestFrameID = strings.Repeat("x", 128)

// bridgeResultSize measures the bridge response frame that carries result.
func bridgeResultSize(result any) (int, error) {
	payload, err := json.Marshal(result)
	if err != nil {
		return 0, err
	}
	frame, err := json.Marshal(Frame{Version: BridgeProtocolVersion, Kind: "response", ID: longestFrameID, Payload: payload})
	return len(frame) + 1, err
}

// resultPresentation is the budget and measurement for one bridge result.
func (room *copilotRoom) resultPresentation(ctx context.Context) (connectorchat.MailboxPresentation, error) {
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return connectorchat.MailboxPresentation{}, err
	}
	return connectorchat.MailboxPresentation{MaxBytes: int(policy.MaxToolResultBytes),
		EncodedSize: func(text string) (int, error) { return bridgeResultSize(text) }}, nil
}

// renderedBridgeMethods maps the bridge's rendered chat methods to the
// shared tool names.
var renderedBridgeMethods = map[string]string{
	"chat.inbox": "inbox", "chat.message": "message", "chat.acknowledge": "acknowledge",
	"chat.history": "history", "chat.snapshot": "room_snapshot", "chat.instructions": "read_instructions",
	"chat.react_add": connectorchat.ToolReactAdd, "chat.react_remove": connectorchat.ToolReactRemove, "chat.reactions": connectorchat.ToolReactions,
	"chat." + connectorchat.ToolQuestionBatchSubmit:   connectorchat.ToolQuestionBatchSubmit,
	"chat." + connectorchat.ToolQuestionBatchWithdraw: connectorchat.ToolQuestionBatchWithdraw,
	"chat." + connectorchat.ToolQuestionBatches:       connectorchat.ToolQuestionBatches,
	"chat." + connectorchat.ToolWorkerConversation:    connectorchat.ToolWorkerConversation,
}

// mailboxTool runs a rendered tool through the shared renderers. The result
// text is presented verbatim by the extension and measured in the bridge
// response frame carrying it.
func (room *copilotRoom) mailboxTool(ctx context.Context, method string, payload json.RawMessage) (connectorchat.RenderedMailbox, error) {
	if err := connectorchat.ValidateRenderedTool(method, payload); err != nil {
		return connectorchat.RenderedMailbox{}, err
	}
	policy, err := room.PresentationSettings(ctx)
	if err != nil {
		return connectorchat.RenderedMailbox{}, err
	}
	// Acknowledging renders only its receipt, so it reads no names.
	snapshot := map[string]any{}
	var query connectorchat.ReadInstructionsRequest
	if method == "read_instructions" {
		_ = json.Unmarshal(payload, &query)
	}
	if method != "acknowledge" && !query.Room {
		if snapshot, err = room.Snapshot(ctx); err != nil {
			return connectorchat.RenderedMailbox{}, err
		}
	}
	presentation, err := connectorchat.MailboxPresentationFromSnapshot(room.Attachment().MemberID, snapshot, policy,
		func(text string) (int, error) { return bridgeResultSize(text) })
	if err != nil {
		return connectorchat.RenderedMailbox{}, err
	}
	ctx, presentation.ResolveSettings = connectorchat.BindOperationSettings(ctx, room)
	return connectorchat.ExecuteRenderedTool(ctx, room, method, payload, presentation)
}

func validIdempotencyKey(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, char := range value {
		if char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || char >= '0' && char <= '9' || strings.ContainsRune("._~-", char) {
			continue
		}
		return false
	}
	return true
}

func interfaceInt64(value any) (int64, bool) {
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(string(number), 10, 64)
	return parsed, err == nil && parsed >= 0
}
