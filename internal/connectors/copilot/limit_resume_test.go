package copilot

import (
	"testing"
	"time"
)

func TestCopilotStructuredQuotaSignals(t *testing.T) {
	at := time.Now()
	for _, code := range []string{"quota", "rate_limit", "authentication", "authorization"} {
		o := copilotLimitObservation("root", "error", code, nativeStatus{}, at)
		if (o.Source == "copilot") != (code == "quota" || code == "rate_limit") || o.ResetsAt != nil {
			t.Fatalf("error type %s classified as %+v", code, o)
		}
	}
	for _, tc := range []struct {
		availability, work string
		success            bool
	}{
		{"available", "working", true},
		{"unavailable", "working", false},
		{"available", "unknown", false},
	} {
		o := copilotLimitObservation("root", "idle", "", nativeStatus{availability: tc.availability, workState: tc.work}, at)
		if o.Succeeded != tc.success || o.Source != "" {
			t.Fatalf("idle following %+v classified as %+v", tc, o)
		}
	}
}
