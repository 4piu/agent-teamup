package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

const (
	queueCommandTimeout = 15 * time.Second
	maximumQueueOutput  = 8 << 10
)

type deliveryDocument struct {
	ID              string          `json:"id"`
	MethodID        string          `json:"method_id"`
	ContractVersion int64           `json:"contract_version"`
	Arguments       json.RawMessage `json:"arguments"`
	State           string          `json:"state"`
	Revision        int64           `json:"revision"`
}

type messageDocument struct {
	ID             string   `json:"id"`
	SenderMemberID string   `json:"sender_member_id"`
	ChannelID      string   `json:"channel_id"`
	Importance     string   `json:"importance"`
	RecipientIDs   []string `json:"recipient_member_ids"`
	Content        struct {
		Format string `json:"format"`
		Text   string `json:"text"`
	} `json:"content"`
}

type startDeliveryResponse struct {
	Disposition string           `json:"disposition"`
	Delivery    deliveryDocument `json:"delivery"`
	Message     messageDocument  `json:"message"`
}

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

	outcome := nativeQueueOutcome{state: "failed", code: "invalid_delivery", summary: "The connector rejected an invalid queue delivery before starting Codex."}
	if delivery.MethodID != QueueMethodID || delivery.ContractVersion != 1 || !emptyJSONObject(delivery.Arguments) {
		return room.finishDelivery(ctx, started.Delivery, outcome)
	}
	message, renderErr := renderQueueMessage(started.Message)
	if renderErr != nil {
		outcome.code = "invalid_message"
		outcome.summary = "The connector could not render the Teamup message; no Codex queue process was started."
		return room.finishDelivery(ctx, started.Delivery, outcome)
	}
	outcome = runNativeQueue(ctx, room.codexBinary, room.Attachment().NativeSubject, message)
	return room.finishDelivery(ctx, started.Delivery, outcome)
}

func emptyJSONObject(raw json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil || len(value) != 0 {
		return false
	}
	var trailing any
	return decoder.Decode(&trailing) == io.EOF
}

func renderQueueMessage(message messageDocument) (string, error) {
	if message.ID == "" || message.SenderMemberID == "" || message.ChannelID == "" || message.Content.Text == "" {
		return "", errors.New("incomplete message")
	}
	if message.Content.Format != "text/plain" && message.Content.Format != "text/markdown" {
		return "", errors.New("unsupported message format")
	}
	return fmt.Sprintf("[Teamup message %s]\nChannel: %s\nFrom: %s\nImportance: %s\n\n%s\n\nDelivery through Teamup does not itself require an acknowledgement or reply. If the message requests a response, or you have substantive results, questions, or blockers to report, use Teamup tools to reply to the sender or message other explicit recipients.",
		message.ID, message.ChannelID, message.SenderMemberID, message.Importance, message.Content.Text), nil
}

type nativeQueueOutcome struct {
	state, code, summary, submissionID string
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
