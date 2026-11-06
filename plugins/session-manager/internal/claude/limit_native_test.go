package claude

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// F-STOP/native-resume-stdout.jsonl:20-32 records the preceding caller's
// completed lifecycle, then an app-started task-notification turn with a new
// system/init but no command_lifecycle started and no result user_message_uuid.
func TestReviewerNativeTurnFramesRunFromThePreviousResult(t *testing.T) {
	for _, lifecycle := range []bool{true, false} {
		t.Run(fmt.Sprintf("native-lifecycle=%v", lifecycle), func(t *testing.T) {
			const caller = "11111111-1111-4111-8111-111111111111"
			const native = "99999999-9999-4999-8999-999999999999"
			limited := make(chan LimitedTurn, 1)
			idle := make(chan struct{}, 1)
			p := newPipedClaude(t, func(c *Controller) {
				c.managed = true
				c.limited = func(turn LimitedTurn) { limited <- turn }
				c.observe = func(kind string, _ error) {
					if kind == "idle" {
						idle <- struct{}{}
					}
				}
			})
			write := func(frame string) {
				t.Helper()
				if _, err := p.answers.Write([]byte(frame + "\n")); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.Land(context.Background(), caller, "mail"); err != nil {
				t.Fatal(err)
			}
			p.drain(t)
			write(`{"type":"command_lifecycle","command_uuid":"` + caller + `","session_id":"` + scriptedSession + `","state":"started"}`)
			write(`{"type":"result","user_message_uuid":"` + caller + `","session_id":"` + scriptedSession + `","is_error":false}`)
			select {
			case <-idle:
			case <-time.After(time.Second):
				t.Fatal("caller did not finish")
			}
			completed := `{"type":"command_lifecycle","command_uuid":"` + caller + `","session_id":"` + scriptedSession + `","state":"completed"}`
			write(completed)
			write(`{"type":"system","subtype":"task_notification","session_id":"` + scriptedSession + `"}`)
			write(`{"type":"system","subtype":"init","session_id":"` + scriptedSession + `"}`)
			if lifecycle {
				write(`{"type":"command_lifecycle","command_uuid":"` + native + `","session_id":"` + scriptedSession + `","state":"started"}`)
			}
			write(`{"type":"assistant","error":"rate_limit","session_id":"` + scriptedSession + `","message":{}}`)
			write(`{"type":"result","session_id":"` + scriptedSession + `","is_error":false}`)
			select {
			case turn := <-limited:
				if turn.RequestID != "" {
					t.Fatalf("native turn names %q", turn.RequestID)
				}
				// L-11 (23ae120): the preceding caller's closing lifecycle frame
				// belongs to this turn; nothing of the caller's turn before its
				// result does.
				if len(turn.Frames) == 0 || string(turn.Frames[0]) != completed {
					t.Fatalf("native limited turn does not start at the previous result: %s", turn.Frames)
				}
				for _, frame := range turn.Frames[1:] {
					if strings.Contains(string(frame), caller) {
						t.Fatalf("native limited turn contains preceding caller's frame: %s", frame)
					}
				}
			case <-time.After(time.Second):
				t.Fatal("no Limited")
			}
		})
	}
}
