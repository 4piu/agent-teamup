package opencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Execution event kinds the watcher reports.
const (
	EventEnqueued    = "enqueued"
	EventStarted     = "started"
	EventDelivered   = "delivered"
	EventSucceeded   = "succeeded"
	EventFailed      = "failed"
	EventInterrupted = "interrupted"
	// EventFrame is any other frame of a session; only Raw and At are set.
	EventFrame = "frame"
)

const maximumEventLine = 4 << 20

// ExecutionEvent is one prompt or run event of a session, from the owned
// server's event stream. Text is present only on EventEnqueued.
type ExecutionEvent struct {
	Kind      string
	SessionID string
	InboxID   string
	Text      string
	Delivery  string
	// Error is the failure's message, Reason an interrupt's reason.
	Error     string
	ErrorType string
	// ErrorStatus is a failure's HTTP status, zero when absent; ErrorMessage its message alone.
	ErrorStatus  int
	ErrorMessage string
	Reason       string
	// RetryAfterMs is a failure's retry-after, zero when absent.
	RetryAfterMs int64
	At           time.Time
	// Raw is the frame as the stream sent it.
	Raw json.RawMessage
}

// WatchExecutions follows the owned server's event stream (`/api/event`) and
// reports prompt and run events until ctx ends or the stream breaks. The
// returned error is nil only when ctx ended; a stream that ended or broke is
// an error, so the caller can tell a lost connection from a stopped watch.
func (controller *Controller) WatchExecutions(ctx context.Context, ready func(), handle func(ExecutionEvent)) error {
	endpoint := *controller.baseURL
	endpoint.Path = "/api/event"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return err
	}
	request.SetBasicAuth("opencode", controller.password)
	request.Header.Set("Accept", "text/event-stream")
	// The shared client has a request timeout that would cut a long stream.
	client := &http.Client{Transport: controller.client.Transport, CheckRedirect: controller.client.CheckRedirect}
	response, err := client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return &streamError{text: "OpenCode event stream request failed", cause: err}
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return &httpStatusError{status: response.StatusCode}
	}
	return readEvents(ctx, response.Body, ready, handle)
}

// streamError is a lost event stream: its text stays the short sentence people
// and logs read, and the transport error behind it stays in the chain, where
// it tells whether the server's process ended.
type streamError struct {
	text  string
	cause error
}

func (e *streamError) Error() string { return e.text }
func (e *streamError) Unwrap() error { return e.cause }

func readEvents(ctx context.Context, body io.Reader, ready func(), handle func(ExecutionEvent)) error {
	reader := bufio.NewReaderSize(body, 64<<10)
	var data bytes.Buffer
	connected := false
	for {
		line, err := readBoundedLine(reader)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, io.EOF) {
				return &streamError{text: "OpenCode event stream ended", cause: err}
			}
			return &streamError{text: "OpenCode event stream broke", cause: err}
		}
		switch {
		case line == "":
			if data.Len() > 0 {
				var frame struct {
					Type string `json:"type"`
				}
				if json.Unmarshal(data.Bytes(), &frame) == nil && frame.Type == "server.connected" && !connected {
					connected = true
					if ready != nil {
						ready()
					}
				}
				if connected {
					if event, ok := parseExecutionEvent(data.Bytes()); ok {
						handle(event)
					}
				}
				data.Reset()
			}
		case strings.HasPrefix(line, "data:"):
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
			if data.Len() > maximumEventLine {
				return errors.New("OpenCode event exceeded its bound")
			}
		}
	}
}

func readBoundedLine(reader *bufio.Reader) (string, error) {
	var line []byte
	for {
		fragment, isPrefix, err := reader.ReadLine()
		if err != nil {
			return "", err
		}
		line = append(line, fragment...)
		if len(line) > maximumEventLine {
			return "", errors.New("line exceeded its bound")
		}
		if !isPrefix {
			return string(line), nil
		}
	}
}

func parseExecutionEvent(raw []byte) (ExecutionEvent, bool) {
	var envelope struct {
		Type    string `json:"type"`
		Created int64  `json:"created"`
		Data    struct {
			SessionID string          `json:"sessionID"`
			InboxID   string          `json:"inboxID"`
			Reason    string          `json:"reason"`
			Error     json.RawMessage `json:"error"`
			Item      struct {
				Type     string `json:"type"`
				Delivery string `json:"delivery"`
				Payload  struct {
					Text string `json:"text"`
				} `json:"payload"`
			} `json:"item"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Data.SessionID == "" {
		return ExecutionEvent{}, false
	}
	event := ExecutionEvent{SessionID: envelope.Data.SessionID, At: time.Now()}
	if envelope.Created > 0 {
		event.At = time.UnixMilli(envelope.Created)
	}
	switch envelope.Type {
	case "session.inbox.enqueued":
		if envelope.Data.Item.Type != "user" || envelope.Data.InboxID == "" {
			return ExecutionEvent{}, false
		}
		event.Kind, event.InboxID = EventEnqueued, envelope.Data.InboxID
		event.Text, event.Delivery = envelope.Data.Item.Payload.Text, envelope.Data.Item.Delivery
	case "session.inbox.delivered":
		if envelope.Data.InboxID == "" {
			return ExecutionEvent{}, false
		}
		event.Kind, event.InboxID = EventDelivered, envelope.Data.InboxID
	case "session.execution.started":
		event.Kind = EventStarted
	case "session.execution.succeeded":
		event.Kind = EventSucceeded
	case "session.execution.failed":
		event.Kind = EventFailed
		var failure struct {
			Type         string `json:"type"`
			Message      string `json:"message"`
			RetryAfterMs int64  `json:"retryAfterMs"`
			Status       int    `json:"status"`
		}
		if json.Unmarshal(envelope.Data.Error, &failure) == nil {
			event.ErrorType, event.RetryAfterMs = failure.Type, failure.RetryAfterMs
			event.ErrorStatus, event.ErrorMessage = failure.Status, failure.Message
			event.Error = strings.TrimSpace(failure.Type + ": " + failure.Message)
		}
	case "session.execution.interrupted":
		event.Kind, event.Reason = EventInterrupted, envelope.Data.Reason
	default:
		event.Kind = EventFrame
	}
	event.Raw = append(json.RawMessage(nil), raw...)
	return event, true
}
