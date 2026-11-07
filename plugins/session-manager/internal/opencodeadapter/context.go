package opencodeadapter

import (
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/opencode"
	"math"
)

type contextTokens struct {
	Input *int64 `json:"input"`
	Cache struct {
		Read  *int64 `json:"read"`
		Write *int64 `json:"write"`
	} `json:"cache"`
}

func (t contextTokens) usage(window *int64) *adapter.ContextUsage {
	var used int64
	for _, v := range []*int64{t.Input, t.Cache.Read, t.Cache.Write} {
		if v == nil || *v < 0 || *v > math.MaxInt64-used {
			return nil
		}
		used += *v
	}
	if window != nil && *window <= 0 {
		window = nil
	}
	return &adapter.ContextUsage{UsedTokens: used, WindowTokens: window}
}
func openCodeMessageContext(raw json.RawMessage, window *int64) *adapter.ContextUsage {
	var message struct {
		Type   string        `json:"type"`
		Tokens contextTokens `json:"tokens"`
	}
	if json.Unmarshal(raw, &message) != nil || message.Type != "assistant" {
		return nil
	}
	return message.Tokens.usage(window)
}
func openCodeStepContext(raw json.RawMessage, window *int64) *adapter.ContextUsage {
	var frame struct {
		Type string `json:"type"`
		Data struct {
			Tokens contextTokens `json:"tokens"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.Type != "session.step.ended" {
		return nil
	}
	return frame.Data.Tokens.usage(window)
}

// The launch catalog is immutable for this process. Model changes select
// only a confirmed model's entry; an absent entry/window is unknown.
func (a *Adapter) selectContextModel(model *opencode.ModelRef) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.contextWindow = nil
	if model != nil {
		a.contextWindow = a.contextWindows[model.ProviderID+"/"+model.ID]
	}
}
