package claude

import (
	"context"
	"testing"
	"time"

	"github.com/4piu/agent-teamup/internal/connectors/connectorchat"
	"github.com/4piu/agent-teamup/internal/connectors/connectorchat/localroom"
)

func TestSaywaitingEventStatuses(t *testing.T) {
	at := time.Now().UTC()
	for _, tc := range []struct{ event, failure, want, reason string }{
		{"user_prompt_submit", "", "busy", ""},
		{"pre_tool_use", "", "busy", ""},
		{"post_tool_use", "", "busy", ""},
		{"post_tool_use_failure", "", "busy", ""},
		{"permission_denied", "", "busy", ""},
		{"permission_request", "", "waiting", "waiting_for_user"},
		{"stop", "", "idle", ""},
		{"session_start_startup", "", "idle", ""},
		{"session_start_resume", "", "idle", ""},
		{"session_start_clear", "", "idle", ""},
		{"stop_failure", "rate_limit", "unavailable", "rate_limited"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			got, err := claudeEventStatusAt(tc.event, tc.failure, at)
			if err != nil || got.Status != tc.want || got.ObservedAt == nil || !got.ObservedAt.Equal(at) {
				t.Fatalf("status=%+v err=%v", got, err)
			}
			if tc.reason == "" {
				if got.Reason != nil {
					t.Fatalf("unexpected reason=%+v", got.Reason)
				}
			} else if got.Reason == nil || got.Reason.Code != tc.reason {
				t.Fatalf("reason=%+v", got.Reason)
			}
		})
	}
	record, ok := hookEventRecord("PermissionRequest", "", "", at)
	if !ok {
		t.Fatal("permission hook not recorded")
	}
	root := t.TempDir()
	if err := writeEventRecord(root, testSessionID, record); err != nil {
		t.Fatal(err)
	}
	got, found, err := readEventRecord(root, testSessionID)
	if err != nil || !found || got.Status != "waiting" || got.Reason == nil || got.Reason.Code != "waiting_for_user" || got.Reason.Summary != "Waiting in its own app." {
		t.Fatalf("record=%+v found=%v err=%v", got, found, err)
	}
}

func TestSaywaitingDeliveryRemainsBusyUntilIdle(t *testing.T) {
	for _, route := range []string{"socket", "tmux"} {
		for _, urgent := range []bool{false, true} {
			t.Run(route+map[bool]string{false: "/normal", true: "/urgent"}[urgent], func(t *testing.T) {
				entered := make(chan struct{})
				p := newOwnDeliveryPort(testSessionID, route, func(context.Context, connectorchat.Prompt) error { close(entered); return nil })
				p.receiptTimeout = 20 * time.Millisecond
				p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "permission_request"})
				result := make(chan localroom.DeliveryResult, 1)
				go func() { result <- p.Submit(context.Background(), ownTestPrompt(), urgent) }()
				<-entered
				for _, event := range []string{"permission_request", "post_tool_use"} {
					p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: event})
					state := p.State()
					if state.Busy != (route == "socket") || state.CanSteer != (route == "socket") {
						t.Fatalf("%s state=%+v", event, state)
					}
					select {
					case got := <-result:
						t.Fatalf("busy receipt wait ended: %+v", got)
					case <-time.After(50 * time.Millisecond):
					}
				}
				p.observeNow(sessionEventInput{NativeSubject: testSessionID, Event: "stop"})
				if p.State().Busy {
					t.Fatal("idle remains busy")
				}
				select {
				case got := <-result:
					if got.Outcome != localroom.DeliveryUncertain {
						t.Fatalf("result=%+v", got)
					}
				case <-time.After(time.Second):
					t.Fatal("idle did not resume receipt timer")
				}
			})
		}
	}
}
