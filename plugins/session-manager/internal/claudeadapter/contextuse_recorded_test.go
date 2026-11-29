package claudeadapter

import (
	"encoding/json"
	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
	"testing"
)

// Verbatim F-CONTEXT frames, 2026-11-06; native IDs are deliberately retained.
func TestContextuseVerbatimClaude(t *testing.T) {
	var events []adapter.Event
	observe := contextFrames(func(e adapter.Event) { events = append(events, e) })
	for _, raw := range []string{`{"type":"system","subtype":"init","session_id":"0e2f36ce-c6de-425a-a625-7488f523b823","model":"claude-haiku-5-5","claude_code_version":"2.1.302"}`, `{"type":"assistant","parent_tool_use_id":null,"message":{"model":"claude-haiku-5-5","usage":{"input_tokens":2,"cache_creation_input_tokens":9034,"cache_read_input_tokens":10836,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":9034},"output_tokens":4,"service_tier":"standard","inference_geo":"global","speed":"standard"}}}`, `{"type":"result","subtype":"success","usage":{"input_tokens":2,"cache_creation_input_tokens":9034,"cache_read_input_tokens":10836,"output_tokens":4,"output_tokens_details":{"thinking_tokens":0},"server_tool_use":{"web_search_requests":0,"web_fetch_requests":0},"service_tier":"standard","cache_creation":{"ephemeral_1h_input_tokens":9034,"ephemeral_5m_input_tokens":0},"inference_geo":"global","iterations":[{"input_tokens":2,"output_tokens":4,"cache_read_input_tokens":10836,"cache_creation_input_tokens":9034,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":9034},"type":"message"}],"speed":"standard","fallback_credit":null},"modelUsage":{"claude-haiku-5-5":{"inputTokens":2,"outputTokens":4,"cacheReadInputTokens":10836,"cacheCreationInputTokens":9034,"webSearchRequests":0,"costUSD":0.0019173600000000001,"contextWindow":1000000,"maxOutputTokens":128000,"thinkingTokens":0,"canonicalModel":"claude-haiku-5-5","provider":"firstParty","costBasis":"list"}},"total_cost_usd":0.0019173600000000001}`} {
		observe(json.RawMessage(raw))
	}
	if len(events) != 1 || events[0].Context == nil || events[0].Context.UsedTokens != 19872 || events[0].Context.WindowTokens == nil || *events[0].Context.WindowTokens != 1000000 {
		t.Fatalf("events=%+v", events)
	}
}

func TestStartupContextIsReplacedByRootResult(t *testing.T) {
	var events []adapter.Event
	observe, startup := contextObservations(func(e adapter.Event) { events = append(events, e) })
	startup(11025, 1000000)
	observe(json.RawMessage(`{"type":"assistant","parent_tool_use_id":null,"message":{"model":"test","usage":{"input_tokens":20,"cache_creation_input_tokens":30,"cache_read_input_tokens":100}}}`))
	observe(json.RawMessage(`{"type":"result","modelUsage":{"test":{"contextWindow":200000}}}`))
	startup(11025, 1000000) // A late callback must not overwrite the turn.
	if len(events) != 2 || events[0].Context == nil || events[1].Context == nil {
		t.Fatalf("events=%+v", events)
	}
	first, last := events[0].Context, events[1].Context
	if first.UsedTokens != 11025 || first.WindowTokens == nil || *first.WindowTokens != 1000000 ||
		last.UsedTokens != 150 || last.WindowTokens == nil || *last.WindowTokens != 200000 {
		t.Fatalf("startup=%+v result=%+v", first, last)
	}
}
