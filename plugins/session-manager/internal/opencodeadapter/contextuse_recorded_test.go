package opencodeadapter

import (
	"encoding/json"
	"testing"
)

// Verbatim F-CONTEXT frames, 2026-11-06; native IDs are deliberately retained.
func TestContextuseVerbatimOpenCode(t *testing.T) {
	window := int64(64000)
	for _, raw := range []string{`{"id":"evt_1b321e32400169kNcDtVjmyquK","created":1794006704932,"type":"session.step.ended","data":{"sessionID":"ses_e4cde1cffffeVfQRz1J4OXROHW","assistantMessageID":"msg_1b321e315001cr3fK4OWcqHtAB","finish":"stop","rawFinish":"stop","tokens":{"input":1234,"output":7,"reasoning":0,"cache":{"read":0,"write":0}},"cost":0},"durable":{"aggregateID":"ses_e4cde1cffffeVfQRz1J4OXROHW","seq":9,"version":1}}`, `{"id":"evt_1b3228378001ttth6MDNBsQZTT","created":1794006745976,"type":"session.step.ended","data":{"sessionID":"ses_e4cde1cffffeVfQRz1J4OXROHW","assistantMessageID":"msg_1b322836e001G4NF0wU3nUgL9W","finish":"stop","rawFinish":"stop","tokens":{"input":1234,"output":7,"reasoning":0,"cache":{"read":0,"write":0}},"cost":0},"durable":{"aggregateID":"ses_e4cde1cffffeVfQRz1J4OXROHW","seq":18,"version":1}}`} {
		usage := openCodeStepContext(json.RawMessage(raw), &window)
		if usage == nil || usage.UsedTokens != 1234 {
			t.Fatal(usage)
		}
	}
	usage := openCodeMessageContext(json.RawMessage(`{"id":"msg_1b321e315001cr3fK4OWcqHtAB","time":{"created":1794006704921,"streamed":1794006704931,"completed":1794006704932},"type":"assistant","agent":"build","model":{"id":"fake-model","providerID":"fakeprov","variant":"default"},"content":[{"type":"text","text":"ok"}],"finish":"stop","rawFinish":"stop","cost":0,"tokens":{"input":1234,"output":7,"reasoning":0,"cache":{"read":0,"write":0}}}`), &window)
	if usage == nil || usage.UsedTokens != 1234 {
		t.Fatal(usage)
	}
}
