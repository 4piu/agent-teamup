package codexadapter

import (
	"encoding/json"
	"testing"
)

// Verbatim F-CONTEXT frames, 2026-11-06; native IDs are deliberately retained.
func TestContextuseVerbatimCodex(t *testing.T) {
	for i, raw := range []string{`{"method":"thread/tokenUsage/updated","params":{"threadId":"01a1b31f-c3c4-7793-a562-dc6b04862190","turnId":"01a1b31f-c3f0-71b3-aa5e-9407ccfb5bab","tokenUsage":{"total":{"totalTokens":13904,"inputTokens":13899,"cachedInputTokens":8064,"cacheWriteInputTokens":0,"outputTokens":5,"reasoningOutputTokens":0},"last":{"totalTokens":13904,"inputTokens":13899,"cachedInputTokens":8064,"cacheWriteInputTokens":0,"outputTokens":5,"reasoningOutputTokens":0},"modelContextWindow":258400}},"emittedAtMs":1794006567432}`, `{"method":"thread/tokenUsage/updated","params":{"threadId":"01a1b31f-c3c4-7793-a562-dc6b04862190","turnId":"01a1b31f-ca38-7891-9da8-2081a015d35d","tokenUsage":{"total":{"totalTokens":13904,"inputTokens":13899,"cachedInputTokens":8064,"cacheWriteInputTokens":0,"outputTokens":5,"reasoningOutputTokens":0},"last":{"totalTokens":17726,"inputTokens":0,"cachedInputTokens":0,"cacheWriteInputTokens":0,"outputTokens":0,"reasoningOutputTokens":0},"modelContextWindow":258400}},"emittedAtMs":1794006568720}`, `{"method":"thread/tokenUsage/updated","params":{"threadId":"01a1b31f-c3c4-7793-a562-dc6b04862190","turnId":"01a1b320-2be5-7842-a21e-8e2c91947e0f","tokenUsage":{"total":{"totalTokens":29608,"inputTokens":29586,"cachedInputTokens":16128,"cacheWriteInputTokens":0,"outputTokens":22,"reasoningOutputTokens":9},"last":{"totalTokens":15704,"inputTokens":15687,"cachedInputTokens":8064,"cacheWriteInputTokens":0,"outputTokens":17,"reasoningOutputTokens":9},"modelContextWindow":258400}},"emittedAtMs":1794006593430}`, `{"method":"thread/tokenUsage/updated","params":{"threadId":"01a1b31f-c3c4-7793-a562-dc6b04862190","turnId":"01a1b320-2be5-7842-a21e-8e2c91947e0f","tokenUsage":{"total":{"totalTokens":29608,"inputTokens":29586,"cachedInputTokens":16128,"cacheWriteInputTokens":0,"outputTokens":22,"reasoningOutputTokens":9},"last":{"totalTokens":15704,"inputTokens":15687,"cachedInputTokens":8064,"cacheWriteInputTokens":0,"outputTokens":17,"reasoningOutputTokens":9},"modelContextWindow":258400}},"emittedAtMs":1794006597825}`} {
		var frame struct {
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		usage, ok := codexContext(frame.Params)
		if !ok {
			t.Fatal("unrecognized native frame")
		}
		if i == 1 {
			if usage != nil {
				t.Fatal(usage)
			}
		} else {
			want := []int64{13904, 0, 15704, 15704}[i]
			if usage == nil || usage.UsedTokens != want || usage.WindowTokens == nil || *usage.WindowTokens != 258400 {
				t.Fatal(usage)
			}
		}
	}
}
