package codex

import (
	"context"
	"encoding/json"
	"sort"
	"time"
)

// UsageLimitExceeded is the codexErrorInfo of a turn refused for the usage limit.
const UsageLimitExceeded = "usageLimitExceeded"

// RateLimitsRead is the model-free account read: the windows of every bucket
// and whether the account may still run ordinary turns (nil when not said).
type RateLimitsRead struct {
	OrdinaryUsageAllowed *bool
	Windows              []RuntimeLimitWindow
}

// ReadRateLimits asks the app server for the account's usage windows. It starts
// no turn and calls no model.
func (c *Controller) ReadRateLimits(ctx context.Context) (RateLimitsRead, error) {
	var response struct {
		OrdinaryUsageAllowed *bool                      `json:"ordinaryUsageAllowed"`
		RateLimits           json.RawMessage            `json:"rateLimits"`
		RateLimitsByLimitID  map[string]json.RawMessage `json:"rateLimitsByLimitId"`
	}
	if err := c.call(ctx, "account/rateLimits/read", map[string]any{"excludeResetCreditDetails": true}, &response, false); err != nil {
		return RateLimitsRead{}, err
	}
	read := RateLimitsRead{OrdinaryUsageAllowed: response.OrdinaryUsageAllowed}
	now := time.Now().UTC()
	const source = "codex.app_server"
	if len(response.RateLimitsByLimitID) > 0 {
		ids := make([]string, 0, len(response.RateLimitsByLimitID))
		for id := range response.RateLimitsByLimitID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			windows, _ := parseRateLimitBucket(response.RateLimitsByLimitID[id], now, source)
			read.Windows = append(read.Windows, windows...)
		}
	} else if len(response.RateLimits) > 0 {
		read.Windows, _ = parseRateLimitBucket(response.RateLimits, now, source)
	}
	return read, nil
}

// ParseRateLimitsPush reads the windows of an account/rateLimits/updated
// notification's params; none for a push whose windows are null.
func ParseRateLimitsPush(params json.RawMessage, at time.Time) []RuntimeLimitWindow {
	var value struct {
		RateLimits json.RawMessage `json:"rateLimits"`
	}
	if json.Unmarshal(params, &value) != nil || len(value.RateLimits) == 0 {
		return nil
	}
	windows, _ := parseRateLimitBucket(value.RateLimits, at, "codex.app_server")
	return windows
}
