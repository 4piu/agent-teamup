package claude

import (
	"context"
	"encoding/json"
	"log"
	"math"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

func (c *Controller) startUsageReadings() {
	c.usagePoll = usagepoll.Start(c.done, func(ctx context.Context) bool {
		outcome, _, err := c.request(ctx, "get_usage", map[string]any{"subtype": "get_usage"})
		if err != nil || ctx.Err() != nil {
			return true
		}
		if outcome.subtype == "error" {
			log.Printf("Claude usage readings disabled: %s", outcome.message)
			return false
		}
		c.publishUsage(getUsageWindows(outcome.payload), outcome.observedAt, "claude.get_usage")
		return true
	})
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
