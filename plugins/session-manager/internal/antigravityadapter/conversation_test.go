package antigravityadapter

import (
	"testing"

	"github.com/4piu/agent-teamup/plugins/session-manager/internal/adapter"
)

func TestConversationAntigravityAcceptsNextInputAfterLocalReply(t *testing.T) {
	r := newRig(t, nil)
	events := r.start(t, "")
	until(t, events, kind(adapter.Idle))
	subject := r.launch("").Subject
	result, err := r.Send(t.Context(), subject, "/usage")
	if err != nil || result.Outcome != "done" || result.Reply == nil || *result.Reply != "Usage summary." {
		t.Fatalf("local command = %+v, %v", result, err)
	}
	result, err = r.Send(t.Context(), subject, "Follow-up")
	if err != nil || result.Outcome != "sent" || result.Reply != nil {
		t.Fatalf("immediate follow-up = %+v, %v", result, err)
	}
	until(t, events, kind(adapter.Idle))
	until(t, events, kind(adapter.Idle))
}
