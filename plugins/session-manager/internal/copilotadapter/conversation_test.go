package copilotadapter

import (
	"testing"
	"time"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestConversationCopilotAcceptsNextInputAfterLocalReply(t *testing.T) {
	const text = "Session ready."
	t.Setenv("COPILOT_ADAPTER_FIXTURE_REPLY", text)
	app, events, subject := startedAdapter(t, false)
	result, err := app.Send(t.Context(), subject, "/session")
	if err != nil || result.Outcome != "done" || result.Reply == nil || *result.Reply != text {
		t.Fatalf("local command = %+v, %v", result, err)
	}
	result, err = app.Send(t.Context(), subject, "Follow-up")
	if err != nil || result.Outcome != "sent" || result.Reply != nil {
		t.Fatalf("immediate follow-up = %+v, %v", result, err)
	}
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for ended := 0; ended < 2; {
		select {
		case e := <-events:
			if e.Kind == adapter.Idle {
				ended++
			}
		case <-timer.C:
			t.Fatalf("observed %d completed turns, want two", ended)
		}
	}
}
