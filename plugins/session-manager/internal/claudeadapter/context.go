package claudeadapter

import (
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"math"
	"sync"
)

// Each launch owns this observer. The native reader invokes it in stream order.
func contextFrames(publish func(adapter.Event)) func(json.RawMessage) {
	var sample *adapter.ContextUsage
	var model string
	return func(raw json.RawMessage) {
		var frame struct {
			Type    string          `json:"type"`
			Parent  json.RawMessage `json:"parent_tool_use_id"`
			Message struct {
				Model string `json:"model"`
				Usage struct {
					Input *int64 `json:"input_tokens"`
					Read  *int64 `json:"cache_read_input_tokens"`
					Write *int64 `json:"cache_creation_input_tokens"`
				} `json:"usage"`
			} `json:"message"`
			Models map[string]struct {
				Window *int64 `json:"contextWindow"`
			} `json:"modelUsage"`
		}
		if json.Unmarshal(raw, &frame) != nil || (len(frame.Parent) > 0 && string(frame.Parent) != "null") {
			return
		}
		switch frame.Type {
		case "assistant":
			var used int64
			for _, v := range []*int64{frame.Message.Usage.Input, frame.Message.Usage.Read, frame.Message.Usage.Write} {
				if v == nil || *v < 0 || *v > math.MaxInt64-used {
					return
				}
				used += *v
			}
			model = frame.Message.Model
			sample = &adapter.ContextUsage{UsedTokens: used}
		case "result":
			var next *adapter.ContextUsage
			if sample != nil {
				next = &adapter.ContextUsage{UsedTokens: sample.UsedTokens}
				if window := frame.Models[model].Window; window != nil && *window > 0 {
					next.WindowTokens = window
				}
			}
			publish(adapter.Event{Kind: adapter.Context, Context: next})
		}
	}
}

// contextObservations gives a root result precedence over a delayed startup
// answer. The stream still owns the estimates taken during a turn.
func contextObservations(publish func(adapter.Event)) (func(json.RawMessage), func(int64, int64)) {
	var mu sync.Mutex
	var resultSeen bool
	frame := contextFrames(func(event adapter.Event) {
		mu.Lock()
		defer mu.Unlock()
		resultSeen = true
		publish(event)
	})
	startup := func(used, window int64) {
		mu.Lock()
		defer mu.Unlock()
		if !resultSeen {
			publish(adapter.Event{Kind: adapter.Context, Context: &adapter.ContextUsage{
				UsedTokens: used, WindowTokens: &window,
			}})
		}
	}
	return frame, startup
}
