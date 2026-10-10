package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/google/uuid"
)

const (
	queueCommandTimeout = 15 * time.Second
	maximumQueueOutput  = 8 << 10
)

const SteerSuccessBoundary = "Codex atomically accepted the exact Teamup message for the manager-owned active turn identified by expectedTurnId; turn completion is not implied."
const StartTurnSuccessBoundary = "Codex accepted a new turn with the exact Teamup message on the manager-owned thread; task completion is not implied."

type deliveryDocument = connectorchat.DeliveryDocument
type messageDocument = connectorchat.DeliveryMessage

type nativeActivity struct {
	Status     string
	Reason     *connectorchat.Reason
	ObservedAt *time.Time
}

func (room *localRoom) deliveries(ctx context.Context) {
	// The delivery loop is background work: it never starts the server.
	ctx = connectorchat.Passive(ctx)
	ticker := time.NewTicker(deliveryPollInterval)
	defer ticker.Stop()
	for {
		_ = room.executePending(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Native invocation and exact receipt recovery have one owner per logical
// session. A replacement room session cannot reconstruct old submission rights.
func (room *localRoom) executePending(ctx context.Context) error {
	room.deliveryMu.Lock()
	defer room.deliveryMu.Unlock()
	session := room.currentSession()
	if room.inputGeneration != session.generation {
		room.inputOwner = connectorchat.InputOwner{}
		room.inputGeneration = session.generation
		room.backlogObservation = ""
		room.inputKey = ""
		room.lastStatusRefresh = time.Time{}
	}
	if room.inputKey != "" {
		return room.executeOwnedInput(ctx)
	}
	room.refreshNativeActivity(ctx)
	var page struct {
		Deliveries []deliveryDocument `json:"deliveries"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	err := room.request(requestCtx, http.MethodGet, "/v1/deliveries?recipient_member_id="+url.QueryEscape(room.Attachment().MemberID)+"&state=pending&limit=100", nil, nil, &page)
	cancel()
	if err != nil || len(page.Deliveries) == 0 {
		return err
	}
	if room.currentSession().generation != room.inputGeneration {
		return nil
	}
	// Live admission is authoritative; sender-visible DTOs need no dispatch mode.
	for _, delivery := range page.Deliveries {
		room.inputKey = "live-" + delivery.ID + "-" + strconv.FormatInt(delivery.Revision, 10)
		room.inputStart = connectorchat.StartInputRequest{Kind: "live", DeliveryID: delivery.ID, ExpectedRevision: delivery.Revision}
		room.inputTransport = &codexInputTransport{room: room, session: room.currentSession()}
		err = room.executeOwnedInput(ctx)
		if err == nil {
			return nil
		}
		var failure *localAPIError
		if !errors.As(err, &failure) {
			return err
		}
		switch failure.code {
		case "input_not_ready", "revision_conflict", "delivery_already_started":
			// Retained input can be gathered below at a safe native boundary.
		case "input_busy", "recipient_paused", "channel_busy":
			return nil
		default:
			return err
		}
	}
	var member struct {
		Status         string `json:"status"`
		DeliveryPaused bool   `json:"delivery_paused"`
	}
	if err := room.request(ctx, http.MethodGet, "/v1/members/"+url.PathEscape(room.Attachment().MemberID), nil, nil, &member); err != nil {
		return err
	}
	var observation strings.Builder
	fmt.Fprintf(&observation, "%d:%s:%t", room.currentSession().generation, member.Status, member.DeliveryPaused)
	for _, delivery := range page.Deliveries {
		fmt.Fprintf(&observation, ":%s", delivery.ID)
	}
	if room.backlogObservation == observation.String() {
		return nil
	}
	room.backlogObservation = observation.String()
	if member.DeliveryPaused || member.Status == "offline" || member.Status == "unavailable" ||
		(room.managedDriver != nil && member.Status != "idle") {
		return nil
	}
	key := "backlog-" + uuid.NewString()
	room.inputKey, room.inputStart = key, connectorchat.StartInputRequest{Kind: "backlog"}
	room.inputTransport = &codexInputTransport{room: room, session: room.currentSession()}
	return room.executeOwnedInput(ctx)
}

func (room *localRoom) executeOwnedInput(ctx context.Context) error {
	_, err := room.inputOwner.Execute(ctx, room.inputTransport, room.inputKey, room.inputStart, room.nativeInput)
	if err == nil {
		room.inputKey = ""
		room.lastStatusRefresh = time.Time{}
	} else {
		if _, _, pending := room.inputOwner.PendingOperation(); !pending {
			room.inputKey = ""
		}
	}
	return err
}

func (room *localRoom) refreshNativeActivity(ctx context.Context) {
	if room.managedDriver == nil {
		room.refreshRolloutActivity(ctx)
		return
	}
	if !room.lastStatusRefresh.IsZero() && time.Since(room.lastStatusRefresh) < 5*time.Second {
		return
	}
	room.lastStatusRefresh = time.Now()
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	response, err := room.managedDriver.Execute(probeCtx, "codex/status", "", "")
	cancel()
	status := nativeActivity{Status: "unknown"}
	if err == nil && response.NativeThreadID == room.subject && response.Outcome == "succeeded" && (response.Status == "idle" || response.Status == "busy") {
		if observed, parseErr := time.Parse(time.RFC3339Nano, response.ObservedAt); parseErr == nil {
			status.Status, status.ObservedAt = response.Status, &observed
		}
	}
	room.mu.Lock()
	room.status = status
	room.mu.Unlock()
	publishCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	_ = room.request(publishCtx, http.MethodPut, "/v1/session/agent-status", room.agentStatusBody(), nil, nil)
	cancel()
}

// refreshRolloutActivity publishes BYOC activity observed in the thread's
// native rollout. The observer is per room, so it restarts with a fresh
// startup scan only when the room itself is recreated.
func (room *localRoom) refreshRolloutActivity(ctx context.Context) {
	if room.rollout == nil {
		room.rollout = newRolloutObserver(room.subject)
	}
	status, changed := room.rollout.poll(time.Now())
	if !changed {
		return
	}
	room.mu.Lock()
	room.status = status
	room.mu.Unlock()
	publishCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	_ = room.request(publishCtx, http.MethodPut, "/v1/session/agent-status", room.agentStatusBody(), nil, nil)
	cancel()
}

func (room *localRoom) nativeInput(ctx context.Context, input connectorchat.DeliveryInput, messages []connectorchat.InputMessage) connectorchat.FinishInputRequest {
	text, err := connectorchat.RenderDeliveryInput(input, messages)
	if err != nil {
		return inputNoEffect("failed", "invalid_message", "The complete original input could not be rendered; nothing was submitted.")
	}
	priority := input.Kind == "live" && input.Priority == "priority"
	var priorityResult *connectorchat.PriorityResult
	if room.managedDriver != nil {
		if priority {
			outcome := runNativeManaged(ctx, room.managedDriver, SteerMethodID, input.ID, text)
			if outcome.state == "succeeded" {
				return connectorchat.FinishInputRequest{Outcome: "succeeded", Boundary: "steered", NativeCorrelation: &outcome.activeTurnID, PriorityResult: &connectorchat.PriorityResult{Action: "steer", Outcome: "applied"}}
			}
			if outcome.state == "outcome_unknown" {
				return connectorchat.FinishInputRequest{Outcome: "outcome_unknown", Boundary: "unknown", Reason: &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}, PriorityResult: &connectorchat.PriorityResult{Action: "steer", Outcome: "unknown"}}
			}
			priorityResult = &connectorchat.PriorityResult{Action: "steer", Outcome: "not_applied", Reason: &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}}
		}
		outcome := runNativeManaged(ctx, room.managedDriver, StartTurnMethodID, input.ID, text)
		if outcome.state == "succeeded" {
			return connectorchat.FinishInputRequest{Outcome: "succeeded", Boundary: "accepted", NativeCorrelation: &outcome.nativeTurnID, PriorityResult: priorityResult}
		}
		if outcome.state == "outcome_unknown" {
			return connectorchat.FinishInputRequest{Outcome: "outcome_unknown", Boundary: "unknown", Reason: &connectorchat.Reason{Code: outcome.code, Summary: outcome.summary}, PriorityResult: priorityResult}
		}
		result := inputNoEffect("deferred", outcome.code, outcome.summary)
		result.PriorityResult = priorityResult
		return result
	}
	outcome := runNativeQueue(ctx, room.codexBinary, room.subject, text)
	if priority {
		priorityResult = &connectorchat.PriorityResult{Action: "none", Outcome: "not_attempted", Reason: &connectorchat.Reason{Code: "priority_route_unavailable", Summary: "This BYOC connector supports native queueing, not steering or cancellation."}}
	}
	if outcome.state == "succeeded" {
		return connectorchat.FinishInputRequest{Outcome: "succeeded", Boundary: "native_queue", NativeCorrelation: &outcome.submissionID, PriorityResult: priorityResult}
	}
	result := inputNoEffect("deferred", outcome.code, outcome.summary)
	result.PriorityResult = priorityResult
	if outcome.state == "outcome_unknown" {
		result.Outcome, result.Boundary = "outcome_unknown", "unknown"
	}
	return result
}

func inputNoEffect(outcome, code, summary string) connectorchat.FinishInputRequest {
	return connectorchat.FinishInputRequest{Outcome: outcome, Boundary: "no_input_effect", Reason: &connectorchat.Reason{Code: code, Summary: summary}}
}

type codexInputTransport struct {
	room    *localRoom
	session roomSession
}

func (transport *codexInputTransport) request(ctx context.Context, method, path string, body []byte, headers map[string]string, target any) error {
	if transport.room.currentSession().generation != transport.session.generation {
		return errors.New("Codex input session retired; old native input cannot be repeated")
	}
	requestCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	defer cancel()
	return localRequestHeaders(requestCtx, transport.session.client, method, path, body, transport.session.handle, headers, target)
}
func (transport *codexInputTransport) StartInput(ctx context.Context, key string, start connectorchat.StartInputRequest) (connectorchat.StartedInput, error) {
	body, err := json.Marshal(start)
	if err != nil {
		return connectorchat.StartedInput{}, err
	}
	var response connectorchat.StartedInput
	err = transport.request(ctx, http.MethodPost, "/v1/session/delivery-inputs:start", body, map[string]string{"Idempotency-Key": key}, &response)
	return response, err
}
func (transport *codexInputTransport) InputMessages(ctx context.Context, id string, after int64, limit int) (connectorchat.InputMessagePage, error) {
	var response connectorchat.InputMessagePage
	err := transport.request(ctx, http.MethodGet, "/v1/delivery-inputs/"+url.PathEscape(id)+"/messages?after_index="+strconv.FormatInt(after, 10)+"&limit="+strconv.Itoa(limit), nil, nil, &response)
	return response, err
}
func (transport *codexInputTransport) FinishInput(ctx context.Context, id string, proof connectorchat.FinishInputRequest) (connectorchat.FinishedInput, error) {
	body, err := json.Marshal(proof)
	if err != nil {
		return connectorchat.FinishedInput{}, err
	}
	var response connectorchat.FinishedInput
	err = transport.request(ctx, http.MethodPost, "/v1/delivery-inputs/"+url.PathEscape(id)+":finish", body, nil, &response)
	return response, err
}

type nativeQueueOutcome struct {
	state, code, summary, submissionID, activeTurnID, nativeTurnID, nativeThreadID string
}

func runNativeManaged(ctx context.Context, driver ManagedDriver, methodID, deliveryID, message string) nativeQueueOutcome {
	response, err := driver.Execute(ctx, methodID, deliveryID, message)
	if err != nil {
		var failure *ManagedDriverError
		if errors.As(err, &failure) && failure.DefiniteNoEffect {
			return nativeQueueOutcome{state: "failed", code: "native_not_executed", summary: "The managed Codex delivery driver was unavailable before native execution."}
		}
		return nativeQueueOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "Codex may have accepted the managed message, but its exact native receipt was unavailable."}
	}
	switch response.Outcome {
	case "succeeded":
		if response.ActiveTurnID != "" && response.NativeThreadID != "" && response.Code == "" && response.Summary == "" {
			switch {
			case methodID == SteerMethodID && response.ReceiptState == "steered":
				return nativeQueueOutcome{state: "succeeded", code: "native_turn_steered", summary: "Codex accepted the exact Teamup message for the bound active turn.", activeTurnID: response.ActiveTurnID, nativeThreadID: response.NativeThreadID}
			case methodID == StartTurnMethodID && response.ReceiptState == "turn_started":
				return nativeQueueOutcome{state: "succeeded", code: "native_turn_started", summary: "Codex started a new turn with the exact Teamup message on the bound thread.", nativeTurnID: response.ActiveTurnID, nativeThreadID: response.NativeThreadID}
			}
		}
	case "failed", "outcome_unknown":
		if response.Code != "" && response.Summary != "" && response.ReceiptState == "" && response.ActiveTurnID == "" {
			return nativeQueueOutcome{state: response.Outcome, code: response.Code, summary: response.Summary}
		}
	}
	return nativeQueueOutcome{state: "outcome_unknown", code: "native_result_unknown", summary: "The Codex managed driver returned an invalid receipt after native execution may have begun."}
}

func runNativeQueue(parent context.Context, binary, subject, message string) nativeQueueOutcome {
	ctx, cancel := context.WithTimeout(parent, queueCommandTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, "queue", "--thread", subject, "--message", message)
	stdout, stderr := &cappedBuffer{limit: maximumQueueOutput}, &cappedBuffer{limit: maximumQueueOutput}
	command.Stdout, command.Stderr = stdout, stderr
	if err := command.Start(); err != nil {
		if errors.Is(err, syscall.E2BIG) {
			return nativeQueueOutcome{state: "failed", code: "backlog_too_large", summary: "The complete input exceeds this operating system's command argument limit. Nothing was submitted; clear pending input if needed."}
		}
		return nativeQueueOutcome{
			state: "failed", code: "native_not_started",
			summary: "The Codex queue process could not start; no native queue effect occurred.",
		}
	}
	if err := command.Wait(); err != nil {
		return nativeQueueOutcome{
			state: "outcome_unknown", code: "native_result_unknown",
			summary: "The Codex queue process did not return recognized success after starting; durable enqueue may have occurred.",
		}
	}
	if stdout.overflow || stderr.overflow {
		return nativeQueueOutcome{
			state: "outcome_unknown", code: "native_result_unknown",
			summary: "The Codex queue process produced an oversized response after starting; durable enqueue may have occurred.",
		}
	}
	submissionID, ok := parseQueueSuccess(stdout.String(), subject)
	if !ok {
		return nativeQueueOutcome{
			state: "outcome_unknown", code: "native_result_unknown",
			summary: "The Codex queue process exited successfully without a recognized receipt; durable enqueue may have occurred.",
		}
	}
	return nativeQueueOutcome{
		state: "succeeded", code: "native_queue_accepted",
		summary: "Codex durably accepted one queued submission for the bound thread.", submissionID: submissionID,
	}
}

func parseQueueSuccess(output, subject string) (string, bool) {
	prefix, suffix := "Queued message ", " for thread "+subject+".\n"
	if !strings.HasPrefix(output, prefix) || !strings.HasSuffix(output, suffix) {
		return "", false
	}
	identifier := strings.TrimSuffix(strings.TrimPrefix(output, prefix), suffix)
	if identifier == "" || len(identifier) > 256 || strings.ContainsAny(identifier, " \t\r\n") {
		return "", false
	}
	return identifier, true
}

type cappedBuffer struct {
	buffer   bytes.Buffer
	limit    int
	overflow bool
}

func (buffer *cappedBuffer) Write(data []byte) (int, error) {
	written := len(data)
	remaining := buffer.limit - buffer.buffer.Len()
	if remaining > 0 {
		if len(data) > remaining {
			_, _ = buffer.buffer.Write(data[:remaining])
		} else {
			_, _ = buffer.buffer.Write(data)
		}
	}
	if len(data) > remaining {
		buffer.overflow = true
	}
	return written, nil
}

func (buffer *cappedBuffer) String() string { return buffer.buffer.String() }
