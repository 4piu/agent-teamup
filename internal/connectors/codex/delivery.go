package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
)

const (
	queueCommandTimeout = 15 * time.Second
	maximumQueueOutput  = 8 << 10
)

const SteerSuccessBoundary = "Codex atomically accepted the exact Teamup message for the manager-owned active turn identified by expectedTurnId; turn completion is not implied."
const StartTurnSuccessBoundary = "Codex accepted a new turn with the exact Teamup message on the manager-owned thread; task completion is not implied."

type deliveryDocument = connectorchat.DeliveryDocument
type messageDocument = connectorchat.DeliveryMessage
type startDeliveryResponse = connectorchat.StartedDelivery

func emptyJSONObject(raw json.RawMessage) bool { return connectorchat.EmptyJSONObject(raw) }

func (room *localRoom) deliveries(ctx context.Context) {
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

func (room *localRoom) executePending(ctx context.Context) error {
	path := "/v1/deliveries?recipient_member_id=" + url.QueryEscape(room.Attachment().MemberID) + "&state=pending&limit=100"
	var page struct {
		Deliveries []deliveryDocument `json:"deliveries"`
	}
	requestCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	err := room.request(requestCtx, http.MethodGet, path, nil, nil, &page)
	cancel()
	if err != nil {
		return err
	}
	for _, delivery := range page.Deliveries {
		if err := room.executeDelivery(ctx, delivery); err != nil {
			return err
		}
	}
	return nil
}

func (room *localRoom) executeDelivery(ctx context.Context, delivery deliveryDocument) error {
	body, _ := json.Marshal(map[string]any{"expected_revision": delivery.Revision})
	var started startDeliveryResponse
	startCtx, cancelStart := context.WithTimeout(ctx, localRequestTimeout)
	err := room.request(startCtx, http.MethodPost, "/v1/deliveries/"+url.PathEscape(delivery.ID)+":start", body, nil, &started)
	cancelStart()
	if err != nil || started.Disposition != "execute" {
		return err
	}

	outcome := nativeQueueOutcome{state: "failed", code: "invalid_delivery", summary: "The connector rejected an invalid Codex delivery before native execution."}
	if (delivery.MethodID != QueueMethodID && delivery.MethodID != SteerMethodID && delivery.MethodID != StartTurnMethodID) || delivery.ContractVersion != 1 || !emptyJSONObject(delivery.Arguments) {
		return room.finishDelivery(ctx, started.Delivery, outcome)
	}
	message, renderErr := renderQueueMessage(started.Message)
	if renderErr != nil {
		outcome.code = "invalid_message"
		outcome.summary = "The connector could not render the Teamup message; no Codex queue process was started."
		return room.finishDelivery(ctx, started.Delivery, outcome)
	}
	if delivery.MethodID == SteerMethodID || delivery.MethodID == StartTurnMethodID {
		if room.managedDriver == nil {
			outcome.code = "native_not_available"
			outcome.summary = "This Codex connector has no manager-owned native delivery controller; no native effect occurred."
		} else {
			outcome = runNativeManaged(ctx, room.managedDriver, delivery.MethodID, started.Delivery.ID, message)
		}
	} else {
		outcome = runNativeQueue(ctx, room.codexBinary, room.Attachment().NativeSubject, message)
	}
	return room.finishDelivery(ctx, started.Delivery, outcome)
}

func renderQueueMessage(message messageDocument) (string, error) {
	return connectorchat.RenderDeliveryMessage(message)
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

func (room *localRoom) finishDelivery(parent context.Context, delivery deliveryDocument, outcome nativeQueueOutcome) error {
	finish := map[string]any{
		"expected_revision": delivery.Revision, "outcome": outcome.state,
		"code": outcome.code, "summary": outcome.summary,
	}
	if outcome.submissionID != "" {
		finish["result"] = map[string]any{"queued_submission_id": outcome.submissionID}
	} else if outcome.activeTurnID != "" && outcome.nativeThreadID != "" {
		finish["result"] = map[string]any{"native_thread_id": outcome.nativeThreadID, "active_turn_id": outcome.activeTurnID}
	} else if outcome.nativeTurnID != "" && outcome.nativeThreadID != "" {
		finish["result"] = map[string]any{"native_thread_id": outcome.nativeThreadID, "native_turn_id": outcome.nativeTurnID}
	}
	body, _ := json.Marshal(finish)
	ctx := parent
	if parent.Err() != nil {
		ctx = context.Background()
	}
	finishCtx, cancel := context.WithTimeout(ctx, localRequestTimeout)
	defer cancel()
	return room.request(finishCtx, http.MethodPost, "/v1/deliveries/"+url.PathEscape(delivery.ID)+":finish", body, nil, nil)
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
