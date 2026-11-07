package copilotadapter

import (
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func copilotContext(raw json.RawMessage, session string) *adapter.ContextUsage {
	var frame struct {
		Session string `json:"sessionId"`
		Update  struct {
			Type string `json:"sessionUpdate"`
			Used *int64 `json:"used"`
			Size *int64 `json:"size"`
		} `json:"update"`
	}
	if json.Unmarshal(raw, &frame) != nil || frame.Session != session || frame.Update.Type != "usage_update" || frame.Update.Used == nil || *frame.Update.Used < 0 {
		return nil
	}
	size := frame.Update.Size
	if size != nil && *size <= 0 {
		size = nil
	}
	return &adapter.ContextUsage{UsedTokens: *frame.Update.Used, WindowTokens: size}
}
