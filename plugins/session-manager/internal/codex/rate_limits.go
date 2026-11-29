package codex

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/usagepoll"
)

// UsageLimitExceeded is the codexErrorInfo of a turn refused for the usage limit.
const UsageLimitExceeded = "usageLimitExceeded"

// Unauthorized is the codexErrorInfo of a turn failed because the account is
// signed out or its token can no longer be refreshed.
const Unauthorized = "unauthorized"

// UsageReadUnauthorized reports whether a usage read was refused because the
// account isn't signed in (TURNFAIL TF-6, SIGNEDOUT SO-1). Two shapes are
// recorded: the usage endpoint's 401 Unauthorized, and JSON-RPC -32600 saying
// account authentication is required to read rate limits.
func UsageReadUnauthorized(err error) bool {
	var rpc *ControllerError
	if !errors.As(err, &rpc) {
		return false
	}
	return strings.Contains(rpc.Message, "failed: 401 Unauthorized") ||
		(rpc.Code == -32600 && strings.HasPrefix(rpc.Message, "codex account authentication required"))
}

// RateLimitsRead is the model-free account read: the windows of every bucket
// and whether the account may still run ordinary turns (nil when not said).
type RateLimitsRead struct {
	OrdinaryUsageAllowed *bool
	Windows              []RuntimeLimitWindow
}

// ReadRateLimits asks the app server for the account's usage windows. It starts
// no turn and calls no model.
func (c *Controller) ReadRateLimits(ctx context.Context) (RateLimitsRead, error) {
	var response rateLimitsResponse
	if err := c.call(ctx, "account/rateLimits/read", map[string]any{"excludeResetCreditDetails": true}, &response, false); err != nil {
		return RateLimitsRead{}, err
	}
	read := RateLimitsRead{OrdinaryUsageAllowed: response.OrdinaryUsageAllowed}
	now := response.observedAt
	const source = "codex.app_server"
	if len(response.RateLimitsByLimitID) > 0 {
		ids := make([]string, 0, len(response.RateLimitsByLimitID))
		for id := range response.RateLimitsByLimitID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			windows, _ := parseUsageLimitBucket(response.RateLimitsByLimitID[id], now, source)
			read.Windows = append(read.Windows, windows...)
		}
	} else if len(response.RateLimits) > 0 {
		read.Windows, _ = parseUsageLimitBucket(response.RateLimits, now, source)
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
	windows, _ := parseUsageLimitBucket(value.RateLimits, at, "codex.app_server")
	return windows
}

type rateLimitsResponse struct {
	observedAt           time.Time
	OrdinaryUsageAllowed *bool                      `json:"ordinaryUsageAllowed"`
	RateLimits           json.RawMessage            `json:"rateLimits"`
	RateLimitsByLimitID  map[string]json.RawMessage `json:"rateLimitsByLimitId"`
}

func (r *rateLimitsResponse) received(at time.Time) { r.observedAt = at }

func (c *Controller) startUsageReadings() {
	logged, reported := false, false
	c.mu.Lock()
	c.usagePoll = usagepoll.Start(c.done, func(ctx context.Context) bool {
		read, err := c.ReadRateLimits(ctx)
		if err != nil {
			if c.usageFailure != nil && ctx.Err() != context.Canceled {
				c.usageFailure(err)
			}
			if UsageReadUnauthorized(err) {
				if !reported && c.usageUnauthorized != nil && ctx.Err() == nil {
					reported = true
					c.usageUnauthorized(err)
				}
				return true
			}
			if c.usageFailure == nil && !logged {
				log.Printf("Codex usage read failed: %v", err)
				logged = true
			}
			return true
		}
		if ctx.Err() == nil && len(read.Windows) > 0 {
			c.usage(read.Windows)
		}
		return true
	})
	c.mu.Unlock()
}
