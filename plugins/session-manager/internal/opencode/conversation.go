package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

type AppCommand struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (c *Controller) Commands(ctx context.Context) ([]AppCommand, error) {
	var raw json.RawMessage
	if err := c.requestBounded(ctx, http.MethodGet, "/api/command", c.locationQuery(), nil, &raw, 5<<20); err != nil {
		return nil, err
	}
	var result struct {
		Data []AppCommand `json:"data"`
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	return result.Data, nil
}

func (c *Controller) SendCommand(ctx context.Context, id, name, args string) error {
	if !ValidSessionID(id) {
		return errors.New("exact OpenCode session ID is required")
	}
	body := map[string]string{"name": name, "text": args, "delivery": "queue"}
	return c.requestBoundedStatus(ctx, http.MethodPost, "/api/session/"+id+"/command", nil, body, nil, maximumResponse, http.StatusNoContent, true)
}

// OpenCode's error envelope carries the person's explanation in message.
func commandRefusalMessage(body io.Reader) string {
	const maxRefusalBytes = 64 << 10
	data, err := io.ReadAll(io.LimitReader(body, maxRefusalBytes+1))
	if err != nil || len(data) > maxRefusalBytes {
		return ""
	}
	var refusal struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &refusal) != nil || strings.TrimSpace(refusal.Message) == "" {
		return ""
	}
	return refusal.Message
}
