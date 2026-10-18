package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"
)

var messageIDPattern = regexp.MustCompile(`^msg_[0-9a-z]{26}$`)

// PromptError classifies a failed prompt submission. DefiniteNoEffect means the
// server refused the request before it queued anything, so nothing can have
// happened; otherwise the outcome is unknown and the same message ID may be
// sent again (the server returns the original item for an ID it already has).
type PromptError struct {
	DefiniteNoEffect bool
	Message          string
	Cause            error
}

func (e *PromptError) Error() string { return "OpenCode prompt: " + e.Message }
func (e *PromptError) Unwrap() error { return e.Cause }

// Prompt queues one user message on a session of the manager's own server. id is
// the message ID the manager chose: the server keeps it, and a second
// submission of the same ID returns the original item and runs no second turn,
// which makes an uncertain submission safe to send again. The message waits
// behind a running turn (delivery queue) and wakes an idle session.
func (controller *Controller) Prompt(ctx context.Context, sessionID, id, text string) error {
	if !sessionIDPattern.MatchString(sessionID) || !messageIDPattern.MatchString(id) ||
		text == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return &PromptError{DefiniteNoEffect: true, Message: "an exact session, message ID and text are required"}
	}
	body := map[string]any{"id": id, "text": text, "delivery": "queue", "resume": true}
	// The item carries more than the manager needs and grows between versions,
	// so it is read undecoded and only its identity is checked.
	var raw json.RawMessage
	err := controller.request(ctx, http.MethodPost, "/api/session/"+sessionID+"/prompt", nil, body, &raw)
	if err != nil {
		var status *httpStatusError
		if errors.As(err, &status) && status.status >= 400 && status.status < 500 {
			return &PromptError{DefiniteNoEffect: true, Message: err.Error(), Cause: err}
		}
		return &PromptError{Message: err.Error(), Cause: err}
	}
	var response struct {
		Data struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionID"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &response) != nil || response.Data.ID != id || response.Data.SessionID != sessionID {
		return &PromptError{Message: "OpenCode returned a different message than the one submitted"}
	}
	return nil
}
