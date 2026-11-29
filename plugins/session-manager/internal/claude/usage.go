package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

func (c *Controller) startUsageReadings() {
	c.usagePoll = usagepoll.Start(c.done, func(ctx context.Context) bool {
		outcome, _, err := c.request(ctx, "get_usage", map[string]any{"subtype": "get_usage"})
		if err != nil || ctx.Err() != nil {
			if c.usageFailure != nil && ctx.Err() != context.Canceled {
				c.usageFailure(fmt.Errorf("get_usage: %w", errors.Join(err, ctx.Err())))
			}
			return true
		}
		if outcome.subtype == "error" {
			if c.usageFailure != nil {
				c.usageFailure(fmt.Errorf("get_usage: %s", outcome.message))
			} else {
				log.Printf("Claude usage readings disabled: %s", outcome.message)
			}
			return false
		}
		c.publishUsage(getUsageWindows(outcome.payload), outcome.observedAt, "claude.get_usage")
		return true
	})
}

func (c *Controller) readStartupContext(publish func(used, window int64)) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	outcome, _, err := c.request(ctx, "get_context_usage", map[string]any{"subtype": "get_context_usage"})
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	var sample struct {
		Used   *int64 `json:"totalTokens"`
		Window *int64 `json:"maxTokens"`
	}
	switch {
	case err != nil:
	case outcome.subtype != "success":
		err = errors.New(outcome.message)
	case json.Unmarshal(outcome.payload, &sample) != nil || sample.Used == nil ||
		sample.Window == nil || *sample.Used < 0 || *sample.Window <= 0:
		err = errors.New("invalid context usage")
	default:
		publish(*sample.Used, *sample.Window)
		return
	}
	if c.usageFailure != nil {
		select {
		case <-c.done:
		default:
			c.usageFailure(fmt.Errorf("get_context_usage: %w", err))
		}
	}
}

func (c *Controller) publishUsage(ws []UsageWindow, at time.Time, source string) {
	if len(ws) == 0 || c.usage == nil {
		return
	}
	for i := range ws {
		ws[i].ObservedAt, ws[i].Source = at, source
	}
	c.usage(ws)
}

func getUsageWindows(raw json.RawMessage) []UsageWindow {
	var answer struct {
		RateLimits map[string]json.RawMessage `json:"rate_limits"`
	}
	if json.Unmarshal(raw, &answer) != nil {
		return nil
	}
	var windows []UsageWindow
	for _, slot := range []struct {
		name    string
		minutes int
	}{{"five_hour", 300}, {"seven_day", 10080}} {
		var w struct {
			Utilization json.RawMessage `json:"utilization"`
			ResetsAt    json.RawMessage `json:"resets_at"`
		}
		if json.Unmarshal(answer.RateLimits[slot.name], &w) != nil {
			continue
		}
		var percent float64
		if len(w.Utilization) == 0 || string(w.Utilization) == "null" || json.Unmarshal(w.Utilization, &percent) != nil || math.IsNaN(percent) || math.IsInf(percent, 0) {
			continue
		}
		var stamp string
		_ = json.Unmarshal(w.ResetsAt, &stamp)
		reset, _ := time.Parse(time.RFC3339Nano, stamp)
		windows = append(windows, UsageWindow{Slot: slot.name, WindowMinutes: slot.minutes, UsedPercent: math.Max(0, math.Min(100, percent)), ResetsAt: reset.UTC()})
	}
	return windows
}
