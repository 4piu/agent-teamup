package claude

import (
	"context"
	"errors"
	"time"
)

// Land acknowledges only a complete write. The connector owns delivery and
// replay; this host primitive has no second delivery ledger or retry loop.
func (c *Controller) Land(ctx context.Context, id, text string) error {
	if !canonicalID.MatchString(id) || text == "" {
		return errors.New("invalid landing")
	}
	c.mu.Lock()
	if !c.managed || c.terminalErr != nil || c.configuring || c.landing != nil {
		c.mu.Unlock()
		return errors.New("Claude input is unavailable")
	}
	wasBusy := c.nativeTurn
	c.nativeTurn = true
	if c.landed == nil {
		c.landed = map[string]bool{}
	}
	c.landed[id] = true
	if !wasBusy {
		// The turn this prompt opens begins here: what came before it is not
		// part of the turn's record.
		c.trace.take()
		c.turnRequest, c.turnSince, c.streamLimited = id, time.Now(), false
	}
	written := make(chan struct{})
	c.landing = written
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.landing = nil
		close(written)
		c.mu.Unlock()
	}()
	err := c.writeBounded(ctx, "land", map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}, "parent_tool_use_id": nil, "session_id": c.currentSessionID(), "uuid": id})
	if err != nil {
		c.mu.Lock()
		delete(c.landed, id)
		if !wasBusy {
			c.nativeTurn = false
		}
		c.mu.Unlock()
	}
	if err == nil && c.observe != nil {
		c.observe("busy", nil)
	}
	return err
}
