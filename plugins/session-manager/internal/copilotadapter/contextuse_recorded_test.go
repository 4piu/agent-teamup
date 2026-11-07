package copilotadapter

import (
	"encoding/json"
	"testing"
)

// Verbatim F-CONTEXT frames, 2026-11-06; native IDs are deliberately retained.
func TestContextuseVerbatimCopilot(t *testing.T) {
	for i, raw := range []string{`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"7e00b0bf-7e8b-4567-ac05-180c11e6a1d8","update":{"sessionUpdate":"usage_update","used":12318,"size":200000}}}`, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"7e00b0bf-7e8b-4567-ac05-180c11e6a1d8","update":{"sessionUpdate":"usage_update","used":61543,"size":200000}}}`} {
		var frame struct {
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		usage := copilotContext(frame.Params, "7e00b0bf-7e8b-4567-ac05-180c11e6a1d8")
		want := []int64{12318, 61543}[i]
		if usage == nil || usage.UsedTokens != want || usage.WindowTokens == nil || *usage.WindowTokens != 200000 {
			t.Fatal(usage)
		}
	}
}
