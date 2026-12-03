package opencode

import (
	"encoding/json"
	"testing"
	"time"
)

func TestOpenCodeQuotaSignal(t *testing.T) {
	at := time.Now().UTC()
	for _, tc := range []struct {
		frame          string
		limit, success bool
		reset          time.Duration
	}{
		{`{"kind":"provider.quota","retry_after_ms":45000}`, true, false, 45 * time.Second},
		{`{"kind":"provider.quota"}`, true, false, 0},
		{`{"kind":"idle"}`, false, false, 0},
		{`{"kind":"succeeded"}`, false, true, 0},
	} {
		status, o, err := decodeSignal("ses_root", at, json.RawMessage(tc.frame))
		if err != nil || status.Status != "idle" || (o.Source == "opencode") != tc.limit || o.Succeeded != tc.success {
			t.Fatalf("%s => status=%+v observation=%+v error=%v", tc.frame, status, o, err)
		}
		if tc.reset == 0 && o.ResetsAt != nil || tc.reset != 0 && (o.ResetsAt == nil || o.ResetsAt.Sub(at) != tc.reset) {
			t.Fatalf("%s yielded wrong reset: %v", tc.frame, o.ResetsAt)
		}
	}
}
