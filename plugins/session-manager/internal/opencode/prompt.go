package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"
)

// PromptError classifies a failed prompt submission. DefiniteNoEffect means the
// server refused the request before it queued anything, so nothing can have
// happened; otherwise the outcome is unknown. Native message IDs are server-owned.
type PromptError struct {
	DefiniteNoEffect bool
	Message          string
	Cause            error
}

func (e *PromptError) Error() string { return "OpenCode prompt: " + e.Message }
func (e *PromptError) Unwrap() error { return e.Cause }

// Prompt queues one user message on a session of the manager's own server. OpenCode chooses the message ID. The message waits
// behind a running turn (delivery queue) and wakes an idle session.
func (controller *Controller) Prompt(ctx context.Context, sessionID, text string) error {
	_, err := controller.PromptMessage(ctx, sessionID, text)
	return err
}

// PromptMessage is Prompt returning the message ID OpenCode chose; the
// session's `session.inbox.delivered` event names it when a turn takes it.
func (controller *Controller) PromptMessage(ctx context.Context, sessionID, text string) (string, error) {
	if !sessionIDPattern.MatchString(sessionID) ||
		text == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return "", &PromptError{DefiniteNoEffect: true, Message: "an exact session and text are required"}
	}
	body := map[string]any{"text": text, "delivery": "queue", "resume": true}
	// The item carries more than the manager needs and grows between versions,
	// so it is read undecoded and only its identity is checked.
	var raw json.RawMessage
	err := controller.request(ctx, http.MethodPost, "/api/session/"+sessionID+"/prompt", nil, body, &raw)
	if err != nil {
		var status *httpStatusError
		if errors.As(err, &status) && status.status >= 400 && status.status < 500 {
			return "", &PromptError{DefiniteNoEffect: true, Message: err.Error(), Cause: err}
		}
		return "", &PromptError{Message: err.Error(), Cause: err}
	}
	var response struct {
		Data struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Data.ID == "" || response.Data.SessionID != sessionID {
		return "", &PromptError{Message: "OpenCode returned a different message than the one submitted"}
	}
	return response.Data.ID, nil
}
