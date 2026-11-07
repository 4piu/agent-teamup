package codexadapter

import (
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func codexContext(raw json.RawMessage) (*adapter.ContextUsage, bool) {
	var frame struct {
		Usage struct {
			Last struct {
				Total *int64 `json:"totalTokens"`
				Input *int64 `json:"inputTokens"`
			} `json:"last"`
			Window *int64 `json:"modelContextWindow"`
		} `json:"tokenUsage"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.Usage.Last.Input == nil || *frame.Usage.Last.Input < 0 {
		return nil, false
	}
	if *frame.Usage.Last.Input == 0 {
		return nil, true
	}
	if frame.Usage.Last.Total == nil || *frame.Usage.Last.Total < 0 {
		return nil, false
	}
	window := frame.Usage.Window
	if window != nil && *window <= 0 {
		window = nil
	}
	return &adapter.ContextUsage{UsedTokens: *frame.Usage.Last.Total, WindowTokens: window}, true
}
