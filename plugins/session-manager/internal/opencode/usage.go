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
	Percent  *float64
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
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(response, &envelope) != nil || len(envelope.Data) == 0 {
		return Usage{}, errors.New("OpenCode API returned an invalid response")
	}
	var usage Usage
	var data struct {
		Go map[string]json.RawMessage `json:"go"`
	}
	if json.Unmarshal(envelope.Data, &data) != nil {
		return Usage{}, errors.New("OpenCode API returned invalid usage data")
	}
	for name, raw := range data.Go {
		var meter struct {
			Percent  json.RawMessage `json:"percent"`
			Limited  bool            `json:"limited"`
			ResetsAt int64           `json:"resetsAt"`
		}
		if string(raw) == "null" || json.Unmarshal(raw, &meter) != nil {
			continue
		}
		var percent *float64
		if json.Unmarshal(meter.Percent, &percent) != nil {
			percent = nil
		}

		if usage.Go == nil {
			usage.Go = map[string]UsageMeter{}
		}
		m := UsageMeter{Percent: percent, Limited: meter.Limited}
		if meter.ResetsAt > 0 {
			reset := time.UnixMilli(meter.ResetsAt).UTC()
			if reset.Year() <= 9999 {
				m.ResetsAt = reset
			}
		}
		usage.Go[name] = m
	}
	return usage, nil
}
