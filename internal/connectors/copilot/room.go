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
	"github.com/google/uuid"
)

const (
	roomRequestTimeout  = 10 * time.Second
	roomStatusFreshness = 60 * time.Second
)

type instruction = connectorchat.Instruction
type attachment = connectorchat.Attachment

// copilotRoom adds only Copilot's own behaviour to the shared session engine:
// the bound project root and its room check, native status with its
// freshness decay, size-gated instruction presentation, and the bridge's
// delivery claim and finish. Lease, pin, epoch, generation, reconnect,
// dormant recovery, events and cleanup have one owner: localroom.Room.
type copilotRoom struct {
	*localroom.Room
	subject string

	mu                  sync.Mutex
	status              nativeStatus
	pendingInstructions []instruction
	instructionsChanged bool
	statusWake          chan struct{}

	// publishMu orders status publishes: each one reads the latest
	// observation and hands it to the shared room before the next starts, so
	// a decay cannot overwrite a fresher signal.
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
	room := &copilotRoom{Room: shared, subject: subject, statusWake: make(chan struct{}, 1),
		status: nativeStatus{availability: "unknown", workState: "unknown", observedAt: time.Now().UTC()}}
	if err := shared.StartWorker(room.decayStatus); err != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), roomRequestTimeout)
		defer cancel()
		return nil, errors.Join(err, shared.Close(closeCtx))
	}
	return room, nil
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
// room, which repeats the latest one on every heartbeat and reattach. An
// observation older than roomStatusFreshness decays to unknown; decayStatus
// publishes that transition when it happens.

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
	select {
	case room.statusWake <- struct{}{}:
	default:
	}
	requestCtx, cancel := context.WithTimeout(connectorchat.Passive(ctx), roomRequestTimeout)
	defer cancel()
	room.publishMu.Lock()
	defer room.publishMu.Unlock()
	return room.UpdateStatus(requestCtx, room.agentStatus(time.Now().UTC()))
}

// agentStatus maps the native observation at now to the published status.
func (room *copilotRoom) agentStatus(now time.Time) localroom.AgentStatus {
	room.mu.Lock()
	status := room.status
	room.mu.Unlock()
	if status.observedAt.IsZero() || now.Sub(status.observedAt) >= roomStatusFreshness {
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

// decayStatus publishes unknown when the current observation expires. A newer
// signal restarts the wait. The shared room keeps the decayed status even if
// this publish fails, so a later heartbeat or reattach carries it.
func (room *copilotRoom) decayStatus(ctx context.Context) {
	for {
		room.mu.Lock()
		observedAt := room.status.observedAt
		room.mu.Unlock()
		timer := time.NewTimer(time.Until(observedAt.Add(roomStatusFreshness)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-room.statusWake:
			timer.Stop()
			continue
		case <-timer.C:
		}
		room.publishMu.Lock()
		room.mu.Lock()
		expired := room.status.observedAt.Equal(observedAt)
		room.mu.Unlock()
		if expired {
			requestCtx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
			_ = room.UpdateStatus(requestCtx, room.agentStatus(time.Now().UTC()))
			cancel()
		}
		room.publishMu.Unlock()
		if !expired {
			continue
		}
		// Nothing changes until the next native signal.
		select {
		case <-ctx.Done():
			return
		case <-room.statusWake:
		}
	}
}

// Instructions: the shared room records every change. Copilot coalesces them
// per channel, presents removals as {channel_id, removed}, and drains only
// what fits the bridge payload.

// collectInstructionUpdatesLocked moves the shared room's recorded changes
// into Copilot's coalescing queue.
func (room *copilotRoom) collectInstructionUpdatesLocked() {
	for _, value := range room.Room.TakeInstructionUpdates() {
		if value.Removed {
			value = instruction{ChannelID: value.ChannelID, Removed: true}
		}
		room.instructionsChanged = true
		replaced := false
		for index, pending := range room.pendingInstructions {
			if pending.ChannelID == value.ChannelID {
				room.pendingInstructions[index] = value
				replaced = true
				break
			}
		}
		if !replaced {
			room.pendingInstructions = append(room.pendingInstructions, value)
		}
	}
}

func (room *copilotRoom) takeInstructionUpdate() bool {
	room.mu.Lock()
	defer room.mu.Unlock()
	room.collectInstructionUpdatesLocked()
	changed := room.instructionsChanged
	room.instructionsChanged = false
	return changed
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

// presentInstructions returns the current context in full, which supersedes
// every pending update.
func (room *copilotRoom) presentInstructions(ctx context.Context) (attachment, error) {
	if err := room.refreshContext(ctx); err != nil {
		return attachment{}, err
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	room.collectInstructionUpdatesLocked()
	value := room.Attachment()
	if err := checkBridgeResponseSize(modelAttachment(value)); err != nil {
		return attachment{}, err
	}
	room.pendingInstructions = nil
	return value, nil
}

// Delivery: the bridge claims one input at a time on the session that claimed
// it, through the shared room's generation-pinned input transport.

type historyInput = connectorchat.HistoryRequest
type sendInput = connectorchat.SendRequest

type claimedDelivery struct {
	Input     connectorchat.DeliveryInput
	Session   uint64
	Prompt    string
	StartKey  string
	Start     connectorchat.StartInputRequest
	Attempts  int
	Transport connectorchat.InputTransport
}

// inputTransport is the shared room's transport pinned to the current
// session, with Copilot's per-call deadline.
func (room *copilotRoom) inputTransport() connectorchat.InputTransport {
	return boundedInputTransport{room.InputTransport()}
}

// claimDelivery retains its key and originating transport across lost start
// and page replies. It never reattaches to recover native invocation permission.
func (room *copilotRoom) claimDelivery(ctx context.Context, claimed *claimedDelivery) (bool, error) {
	if claimed.Input.ID == "" {
		if claimed.Start.Kind == "" {
			if room.SessionGeneration() != claimed.Session {
				return false, errors.New("originating Copilot logical session retired; input must not be repeated")
			}
			pending, err := room.PendingDeliveries(connectorchat.Passive(ctx), room.Attachment().MemberID, 100)
			if err != nil {
				return false, err
			}
			if room.SessionGeneration() != claimed.Session {
				return false, errors.New("originating Copilot logical session retired; input must not be repeated")
			}
			if len(pending) == 0 {
				return false, nil
			}
			candidate := pending[0]
			claimed.Start = connectorchat.StartInputRequest{Kind: "live", DeliveryID: candidate.ID, ExpectedRevision: candidate.Revision}
		}
		claimed.Attempts++
		started, err := claimed.Transport.StartInput(ctx, claimed.StartKey, claimed.Start)
		var rejection connectorchat.ResponseError
		if errors.As(err, &rejection) && claimed.Start.Kind == "live" && (rejection.APIErrorCode() == "input_not_ready" || rejection.APIErrorCode() == "revision_conflict" || rejection.APIErrorCode() == "delivery_already_started") {
			claimed.StartKey = "copilot-backlog-" + uuid.NewString()
			claimed.Start = connectorchat.StartInputRequest{Kind: "backlog"}
			claimed.Attempts = 1
			started, err = claimed.Transport.StartInput(ctx, claimed.StartKey, claimed.Start)
		}
		if err != nil {
			return false, err
		}
		if started.Input == nil {
			return false, nil
		}
		claimed.Input = *started.Input
		if claimed.Input.State == "finished" {
			return false, nil
		}
		if started.IdempotencyReplayed && claimed.Attempts == 1 {
			return false, errors.New("Copilot invocation ledger was lost; retire the logical session rather than repeat native input")
		}
	}
	if claimed.Input.State != "executing" {
		return false, errors.New("Copilot input is not executable")
	}
	if claimed.Prompt == "" {
		messages, err := connectorchat.ReadInputMessages(ctx, claimed.Transport, claimed.Input)
		if err != nil {
			return false, err
		}
		claimed.Prompt, err = connectorchat.RenderDeliveryInput(claimed.Input, messages)
		if err != nil {
			return false, err
		}
	}
	return true, nil
}

type nativeDeliveryOutcome struct {
	state, code, summary, nativeMessageID string
}

func (room *copilotRoom) finishDelivery(ctx context.Context, claimed *claimedDelivery, outcome nativeDeliveryOutcome) error {
	if claimed == nil || claimed.Input.ID == "" {
		return errors.New("Copilot native input is not active")
	}
	proof := connectorchat.FinishInputRequest{ExpectedRevision: claimed.Input.Revision, Outcome: outcome.state}
	switch outcome.state {
	case "succeeded":
		proof.Boundary = "native_queue"
		proof.NativeCorrelation = &outcome.nativeMessageID
		if claimed.Input.Priority == "priority" {
			proof.PriorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: &connectorchat.Reason{Code: "priority_queue_only", Summary: "Copilot accepted the message in its native queue; receiver-context steering was not attempted."}}
		}
	case "failed", "deferred":
		proof.Boundary = "no_input_effect"
		proof.Reason = &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}
	default:
		proof.Boundary = "unknown"
		proof.Reason = &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}
	}
	result, err := claimed.Transport.FinishInput(ctx, claimed.Input.ID, proof)
	if err == nil && (result.Input.ID != claimed.Input.ID || result.Input.State != "finished" || result.Input.Receipt == nil) {
		return errors.New("Copilot native input completion acknowledgement is incomplete")
	}
	return err
}

// boundedInputTransport keeps Copilot's per-call input deadline on the shared
// generation-pinned transport.
type boundedInputTransport struct{ connectorchat.InputTransport }

func (transport boundedInputTransport) StartInput(ctx context.Context, key string, input connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	return transport.InputTransport.StartInput(ctx, key, input)
}

func (transport boundedInputTransport) InputMessages(ctx context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	return transport.InputTransport.InputMessages(ctx, id, after, limit)
}

func (transport boundedInputTransport) FinishInput(ctx context.Context, id string, input connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	ctx, cancel := context.WithTimeout(ctx, roomRequestTimeout)
	defer cancel()
	return transport.InputTransport.FinishInput(ctx, id, input)
}

// Chat: Copilot keeps its own input validation and messages, then uses the
// shared room for the request.

func (room *copilotRoom) snapshot(ctx context.Context) (map[string]any, error) {
	return room.Snapshot(ctx)
}

func (room *copilotRoom) history(ctx context.Context, input historyInput, inbox bool) (map[string]any, error) {
	if input.AfterSequence != nil && input.AtOrBeforeSequence != nil {
		return nil, errors.New("after_sequence and at_or_before_sequence are mutually exclusive")
	}
	if input.AfterSequence != nil && *input.AfterSequence < 0 || input.AtOrBeforeSequence != nil && *input.AtOrBeforeSequence < 0 {
		return nil, errors.New("message sequence cannot be negative")
	}
	if input.Limit < 0 || input.Limit > 100 {
		return nil, errors.New("limit must be between 1 and 100 when set")
	}
	return room.History(ctx, input, inbox)
}

func (room *copilotRoom) send(ctx context.Context, input sendInput) (map[string]any, error) {
	if input.IdempotencyKey == "" || input.ChannelID == "" || len(input.RecipientMemberIDs) == 0 || input.Text == "" {
		return nil, errors.New("idempotency_key, channel_id, recipient_member_ids, and text are required")
	}
	if !validIdempotencyKey(input.IdempotencyKey) {
		return nil, errors.New("invalid idempotency_key")
	}
	if input.Format == "" {
		input.Format = "text/plain"
	}
	if input.Format != "text/plain" && input.Format != "text/markdown" {
		return nil, errors.New("format must be text/plain or text/markdown")
	}
	if input.Priority == "" {
		input.Priority = "normal"
	}
	if input.Priority != "normal" && input.Priority != "priority" {
		return nil, errors.New("priority must be normal or priority")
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

// sendWaitBudget reads routing configuration without presenting or consuming
// the pending instructions meant for the actual tool result.
func (room *copilotRoom) sendWaitBudget(ctx context.Context) (int64, error) {
	snapshot, err := room.snapshot(ctx)
	if err != nil {
		return 0, err
	}
	budget, ok := interfaceInt64(snapshot["send_wait_timeout_ms"])
	if !ok || budget <= 0 || budget > int64((time.Duration(1<<63-1)-roomRequestTimeout)/time.Millisecond) {
		return 0, errors.New("invalid room send wait timeout")
	}
	return budget, nil
}

func (room *copilotRoom) acknowledge(ctx context.Context, through int64) (map[string]any, error) {
	if through < 0 {
		return nil, errors.New("through_sequence cannot be negative")
	}
	return room.Acknowledge(ctx, through)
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
