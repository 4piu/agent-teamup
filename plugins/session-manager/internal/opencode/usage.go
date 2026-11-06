package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// UsageMeter is one meter of the account's OpenCode Go allowance.
type UsageMeter struct {
	Limited  bool
	ResetsAt time.Time
}

// Usage is the account's allowance read. Go is nil when the account reports
// no usage (`data: null`) or no Go meters.
type Usage struct {
	Go map[string]UsageMeter
}

// ReadUsage asks the owned server for the account's usage meters. It calls no
// model.
func (controller *Controller) ReadUsage(ctx context.Context) (Usage, error) {
	var response json.RawMessage
	if err := controller.request(ctx, http.MethodGet, "/api/experimental/usage/limits", controller.locationQuery(), nil, &response); err != nil {
		return Usage{}, err
	}
	var envelope struct {
		Data *struct {
			Go map[string]struct {
				Limited  bool  `json:"limited"`
				ResetsAt int64 `json:"resetsAt"`
			} `json:"go"`
		} `json:"data"`
	}
	if json.Unmarshal(response, &envelope) != nil {
		return Usage{}, errors.New("OpenCode API returned an invalid response")
	}
	var usage Usage
	if envelope.Data == nil {
		return usage, nil
	}
	for name, meter := range envelope.Data.Go {
		if usage.Go == nil {
			usage.Go = map[string]UsageMeter{}
		}
		m := UsageMeter{Limited: meter.Limited}
		if meter.ResetsAt > 0 {
			m.ResetsAt = time.UnixMilli(meter.ResetsAt)
		}
		usage.Go[name] = m
	}
	return usage, nil
}
