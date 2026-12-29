package codex

import (
	"context"
	"encoding/json"
	"errors"
)

func (c *Controller) ReviewChanges(ctx context.Context, threadID string) error {
	if !canonicalID.MatchString(threadID) {
		return errors.New("review requires exact thread ID")
	}
	var response json.RawMessage
	return c.call(ctx, "review/start", map[string]any{
		"threadId": threadID,
		"target":   map[string]string{"type": "uncommittedChanges"},
		"delivery": "inline",
	}, &response, true)
}

func (c *Controller) SetDaybreak(ctx context.Context, threadID string, enabled bool) error {
	if !canonicalID.MatchString(threadID) {
		return errors.New("metadata update requires exact thread ID")
	}
	var response json.RawMessage
	if err := c.call(ctx, "thread/metadata/update", map[string]any{"threadId": threadID, "daybreakEnabled": enabled}, &response, true); err != nil {
		return err
	}
	thread, err := c.Read(ctx, threadID, false)
	if err != nil {
		return err
	}
	if thread.DaybreakEnabled == nil || *thread.DaybreakEnabled != enabled {
		return errors.New("Codex didn't confirm the Daybreak setting.")
	}
	return nil
}
